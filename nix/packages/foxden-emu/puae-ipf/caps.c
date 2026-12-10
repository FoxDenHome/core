/*
 * IPF (SPS/CAPS) floppy disk images for PUAE, without the SPS decoder library
 * (capsimg), whose licence doesn't allow linking it into PUAE. Replaces PUAE's
 * sources/src/caps/caps.c, with the same functions (include/caps.h).
 *
 * The decoding is a port to C of MAME's src/lib/formats/ipf_dsk.cpp:
 *
 * Copyright (c) Olivier Galibert
 * All rights reserved.
 *
 * Redistribution and use in source and binary forms, with or without
 * modification, are permitted provided that the following conditions are met:
 *
 * 1. Redistributions of source code must retain the above copyright notice,
 *    this list of conditions and the following disclaimer.
 * 2. Redistributions in binary form must reproduce the above copyright notice,
 *    this list of conditions and the following disclaimer in the documentation
 *    and/or other materials provided with the distribution.
 * 3. Neither the name of the copyright holder nor the names of its contributors
 *    may be used to endorse or promote products derived from this software
 *    without specific prior written permission.
 *
 * THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS "AS IS"
 * AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT LIMITED TO, THE
 * IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE
 * ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT HOLDER OR CONTRIBUTORS BE
 * LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL, SPECIAL, EXEMPLARY, OR
 * CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT LIMITED TO, PROCUREMENT OF
 * SUBSTITUTE GOODS OR SERVICES; LOSS OF USE, DATA, OR PROFITS; OR BUSINESS
 * INTERRUPTION) HOWEVER CAUSED AND ON ANY THEORY OF LIABILITY, WHETHER IN
 * CONTRACT, STRICT LIABILITY, OR TORT (INCLUDING NEGLIGENCE OR OTHERWISE)
 * ARISING IN ANY WAY OUT OF THE USE OF THIS SOFTWARE, EVEN IF ADVISED OF THE
 * POSSIBILITY OF SUCH DAMAGE.
 *
 * What MAME makes of a track: a cell per bit, each a flux transition (1), none
 * (0) or unmagnetized (weak: reads as noise), with a duration (2000 = 2 us, the
 * nominal cell; copy protections speed parts of a track up or down), and the
 * write splice. PUAE gets the bits (weak cells random on every revolution:
 * multirev), the durations per byte with 1000 as nominal (tracktiming, as
 * fdi2raw.c fills it) and the splice (gapoffset, in bits).
 */

#include "sysconfig.h"
#include "sysdeps.h"

#ifdef CAPS

#include <stdint.h>
#include <stdlib.h>
#include <string.h>

#include "zfile.h"
#include "uae.h"
#include "caps.h"

enum { LV_0, LV_1, LV_N };

#define NOMINAL_TIME 2000
/* An unformatted track: as long as PUAE's own (disk.c FLOPPY_WRITE_LEN_PAL bytes) */
#define NOISE_TRACK_CELLS (12668 * 8)
/* What PUAE's buffers take: tracktiming (disk.c, 0x4000 entries without HD drives)
 * has one per 8 cells. Long tracks are about 112000 cells. */
#define MAX_TRACK_CELLS (0x4000 * 8)

struct ipf_track {
	uint32_t cylinder, head, type;
	uint32_t size_cells, index_cells, block_count;
	int info_set;
	const uint8_t *data;
	uint32_t data_size;
};

struct ipf_image {
	uint8_t *buf;
	struct ipf_track *tracks; /* by the images' own index */
	uint32_t tcount;
	uint32_t encoder_type;
	uint32_t min_cylinder, max_cylinder, min_head, max_head;

	/* The track generated last: cyl * 2 + head, -1 for none */
	int cur;
	uint8_t *lev;
	uint16_t *tim;
	uint32_t cells;
	int splice; /* -1: none */
	int weak, timed;
};

static struct ipf_image *images[4];

/* ---------- Parsing (MAME: parse ... scan_all_tags) ---------- */

static uint32_t get_u32be(const uint8_t *p)
{
	return ((uint32_t)p[0] << 24) | ((uint32_t)p[1] << 16) | ((uint32_t)p[2] << 8) | p[3];
}

static uint32_t rb(const uint8_t **p, int count)
{
	uint32_t v = 0;
	int i;
	for (i = 0; i < count; i++)
		v = (v << 8) | *(*p)++;
	return v;
}

static uint32_t crc32r(const uint8_t *data, uint32_t size)
{
	uint32_t crc = 0xffffffff, i;
	int j;
	for (i = 0; i != size; i++) {
		crc ^= data[i];
		for (j = 0; j < 8; j++)
			crc = crc & 1 ? (crc >> 1) ^ 0xedb88320 : crc >> 1;
	}
	return ~crc;
}

static struct ipf_track *get_index(struct ipf_image *im, uint32_t idx)
{
	if (idx > 1000)
		return NULL;
	if (idx >= im->tcount) {
		struct ipf_track *t = realloc(im->tracks, (idx + 1) * sizeof(*t));
		if (!t)
			return NULL;
		memset(t + im->tcount, 0, (idx + 1 - im->tcount) * sizeof(*t));
		im->tracks = t;
		im->tcount = idx + 1;
	}
	return &im->tracks[idx];
}

static int parse_info(struct ipf_image *im, const uint8_t *info)
{
	if (get_u32be(info + 12) != 1) /* media type: floppy */
		return 0;
	im->encoder_type = get_u32be(info + 16); /* 1 CAPS, 2 SPS */
	if (im->encoder_type != 1 && im->encoder_type != 2)
		return 0;
	if (get_u32be(info + 20) != 1) /* encoder revision */
		return 0;
	im->min_cylinder = get_u32be(info + 36);
	im->max_cylinder = get_u32be(info + 40);
	im->min_head = get_u32be(info + 44);
	im->max_head = get_u32be(info + 48);
	return im->min_cylinder <= im->max_cylinder && im->max_cylinder < 100
		&& im->min_head <= im->max_head && im->max_head < 2;
}

static int parse_imge(struct ipf_image *im, const uint8_t *imge)
{
	struct ipf_track *t = get_index(im, get_u32be(imge + 64));
	if (!t)
		return 0;
	t->info_set = 1;
	t->cylinder = get_u32be(imge + 12);
	if (t->cylinder < im->min_cylinder || t->cylinder > im->max_cylinder)
		return 0;
	t->head = get_u32be(imge + 16);
	if (t->head < im->min_head || t->head > im->max_head)
		return 0;
	t->type = get_u32be(imge + 20);
	if (get_u32be(imge + 24) != 1) /* signal type: 2 us cells */
		return 0;
	t->index_cells = get_u32be(imge + 36);
	t->size_cells = get_u32be(imge + 48);
	t->block_count = get_u32be(imge + 52);
	if (get_u32be(imge + 56) != 0) /* encoder process */
		return 0;
	return 1;
}

static int parse_data(struct ipf_image *im, const uint8_t *data, uint32_t *pos, uint32_t max_extra_size)
{
	struct ipf_track *t = get_index(im, get_u32be(data + 24));
	if (!t)
		return 0;
	t->data = data + 28;
	t->data_size = get_u32be(data + 12);
	if (t->data_size > max_extra_size)
		return 0;
	if (crc32r(t->data, t->data_size) != get_u32be(data + 20))
		return 0;
	*pos += t->data_size;
	return 1;
}

static int scan_one_tag(uint8_t *data, size_t size, uint32_t *pos, uint8_t **tag, uint32_t *tsize)
{
	uint32_t crc;
	if (size - *pos < 12)
		return 0;
	*tag = &data[*pos];
	*tsize = get_u32be(*tag + 4);
	if (*tsize < 12 || size - *pos < *tsize)
		return 0;
	crc = get_u32be(*tag + 8);
	(*tag)[8] = (*tag)[9] = (*tag)[10] = (*tag)[11] = 0;
	if (crc32r(*tag, *tsize) != crc)
		return 0;
	*pos += *tsize;
	return 1;
}

static int scan_all_tags(struct ipf_image *im, uint8_t *data, size_t size)
{
	uint32_t pos = 0, tsize;
	uint8_t *tag;
	int info = 0;
	while (pos != size) {
		if (!scan_one_tag(data, size, &pos, &tag, &tsize))
			return 0;
		switch (get_u32be(tag)) {
		case 0x43415053: /* CAPS */
			if (tsize != 12)
				return 0;
			break;
		case 0x494e464f: /* INFO */
			if (tsize != 96 || !parse_info(im, tag))
				return 0;
			info = 1;
			break;
		case 0x494d4745: /* IMGE */
			if (tsize != 80 || !info || !parse_imge(im, tag))
				return 0;
			break;
		case 0x44415441: /* DATA */
			if (tsize != 28 || !parse_data(im, tag, &pos, size - pos))
				return 0;
			break;
		default: /* TRCK, CTEX, CTEI, ...: nothing needed */
			break;
		}
	}
	return info;
}

/* ---------- Track generation (MAME: generate_track and what it calls) ---------- */

struct gen {
	uint8_t *lev;
	uint16_t *tim;
	uint32_t encoder_type;
};

static void track_write_raw(struct gen *g, uint32_t *tpos, const uint8_t *data, uint32_t cells, int *context)
{
	uint32_t i;
	for (i = 0; i != cells; i++)
		g->lev[(*tpos)++] = data[i >> 3] & (0x80 >> (i & 7)) ? LV_1 : LV_0;
	if (cells)
		*context = g->lev[*tpos - 1] == LV_1;
}

static void track_write_mfm(struct gen *g, uint32_t *tpos, const uint8_t *data, uint32_t start_offset, uint32_t patlen, uint32_t cells, int *context)
{
	uint32_t i;
	patlen *= 2;
	for (i = 0; i != cells; i++) {
		uint32_t pos = (i + start_offset) % patlen;
		int bit = (data[pos >> 4] & (0x80 >> ((pos >> 1) & 7))) != 0;
		if (pos & 1) {
			g->lev[(*tpos)++] = bit ? LV_1 : LV_0;
			*context = bit;
		} else
			g->lev[(*tpos)++] = *context || bit ? LV_0 : LV_1;
	}
}

static void track_write_weak(struct gen *g, uint32_t *tpos, uint32_t cells)
{
	uint32_t i;
	for (i = 0; i != cells; i++)
		g->lev[(*tpos)++] = LV_N;
}

static int generate_block_data(struct gen *g, const uint8_t *data, const uint8_t *dlimit, uint32_t tpos, uint32_t tlimit, int dmb, int raw, int *context)
{
	for (;;) {
		uint8_t val;
		uint32_t param;
		uint64_t tleft, bitcount, bytecount;
		if (data >= dlimit)
			return 0;
		val = *data++;
		if ((val >> 5) > dlimit - data)
			return 0;
		param = rb(&data, val >> 5);
		tleft = tlimit - tpos;
		bitcount = dmb ? (uint64_t)param : (uint64_t)param * 8;
		bytecount = (bitcount + 7) / 8;
		switch (val & 0x1f) {
		case 0: /* end of description */
			return !tleft;
		case 1: /* sync mark, unencoded cells */
			if (raw || bitcount > tleft || bytecount > (uint64_t)(dlimit - data))
				return 0;
			track_write_raw(g, &tpos, data, (uint32_t)bitcount, context);
			data += bytecount;
			break;
		case 2: /* MFM-decoded data bytes */
		case 3: /* MFM-decoded gap bytes */
			if (raw || 2 * bitcount > tleft || bytecount > (uint64_t)(dlimit - data))
				return 0;
			track_write_mfm(g, &tpos, data, 0, (uint32_t)bitcount, (uint32_t)(2 * bitcount), context);
			data += bytecount;
			break;
		case 4: /* raw cell bits, size in bytes whatever the data size mode */
			if (!raw)
				return 0;
			bitcount = (uint64_t)param * 8;
			bytecount = param;
			if (bitcount > tleft || bytecount > (uint64_t)(dlimit - data))
				return 0;
			track_write_raw(g, &tpos, data, (uint32_t)bitcount, context);
			data += bytecount;
			break;
		case 5: /* weak bytes */
			if (raw || 2 * bitcount > tleft)
				return 0;
			track_write_weak(g, &tpos, (uint32_t)(2 * bitcount));
			*context = 0;
			break;
		default:
			return 0;
		}
	}
}

static int generate_block_gap_0(struct gen *g, uint32_t gap_cells, uint8_t pattern, uint32_t *spos, uint32_t ipos, uint32_t *tpos, int *context)
{
	uint32_t delta = 0;
	*spos = ipos >= 16 && ipos + 16 <= gap_cells ? ipos : gap_cells >> 1;
	track_write_mfm(g, tpos, &pattern, 0, 8, *spos, context);
	if (gap_cells & 1) {
		g->lev[(*tpos)++] = LV_0;
		delta++;
	}
	track_write_mfm(g, tpos, &pattern, *spos + delta - gap_cells, 8, gap_cells - *spos - delta, context);
	return 1;
}

static int gap_description_to_reserved_size(const uint8_t **data, const uint8_t *dlimit, uint32_t *res_size)
{
	*res_size = 0;
	for (;;) {
		uint8_t val;
		uint32_t param;
		if (*data >= dlimit)
			return 0;
		val = *(*data)++;
		if ((val >> 5) > dlimit - *data)
			return 0;
		param = rb(data, val >> 5);
		switch (val & 0x1f) {
		case 0:
			return 1;
		case 1:
			*res_size += param * 2;
			break;
		case 2:
			if ((param + 7) / 8 > (uint32_t)(dlimit - *data))
				return 0;
			*data += (param + 7) / 8;
			break;
		default:
			return 0;
		}
	}
}

static int generate_gap_from_description(struct gen *g, const uint8_t **data, const uint8_t *dlimit, uint32_t tpos, uint32_t size, int pre, int *context)
{
	const uint8_t *data1 = *data;
	uint32_t res_size, pattern_size = 0, pos = 0, block_size = 0;
	uint8_t pattern[16];

	if (!gap_description_to_reserved_size(&data1, dlimit, &res_size))
		return 0;
	if (res_size > size)
		return 0;
	memset(pattern, 0, sizeof(pattern));

	for (;;) {
		uint8_t val = *(*data)++;
		uint32_t param = rb(data, val >> 5);
		switch (val & 0x1f) {
		case 0:
			return size == pos;
		case 1:
			if (block_size)
				return 0;
			block_size = param * 2;
			pattern_size = 0;
			break;
		case 2:
			pattern_size = param;
			if (pattern_size > sizeof(pattern) * 8)
				return 0;
			memcpy(pattern, *data, (pattern_size + 7) / 8);
			*data += (pattern_size + 7) / 8;
			if (pre) {
				/* The last data sample of a forward gap stream is the loop point */
				if (*data < dlimit && !(**data & 0x1f))
					block_size = size - pos;
				else if (!block_size)
					block_size = pattern_size;
				if (pos + block_size > size)
					return 0;
				track_write_mfm(g, &tpos, pattern, 0, pattern_size, block_size, context);
				pos += block_size;
			} else {
				if (pos == 0 && block_size && res_size != size)
					block_size = size - (res_size - block_size);
				if (!block_size)
					block_size = size - res_size;
				if (pos + block_size > size)
					return 0;
				track_write_mfm(g, &tpos, pattern, (uint32_t)0 - block_size, pattern_size, block_size, context);
				pos += block_size;
			}
			block_size = 0;
			break;
		}
	}
}

static int generate_block_gap_1(struct gen *g, uint32_t gap_cells, uint32_t *spos, uint32_t ipos, const uint8_t *data, const uint8_t *dlimit, uint32_t tpos, int *context)
{
	*spos = ipos >= 16 && ipos < gap_cells - 16 ? ipos : 0;
	return generate_gap_from_description(g, &data, dlimit, tpos, gap_cells, 1, context);
}

static int generate_block_gap_2(struct gen *g, uint32_t gap_cells, uint32_t *spos, uint32_t ipos, const uint8_t *data, const uint8_t *dlimit, uint32_t tpos, int *context)
{
	*spos = ipos >= 16 && ipos < gap_cells - 16 ? ipos : gap_cells;
	return generate_gap_from_description(g, &data, dlimit, tpos, gap_cells, 0, context);
}

static int generate_block_gap_3(struct gen *g, uint32_t gap_cells, uint32_t *spos, uint32_t ipos, const uint8_t *data, const uint8_t *dlimit, uint32_t tpos, int *context)
{
	uint32_t presize, postsize, delta, usable;
	const uint8_t *data1 = data;
	if (!gap_description_to_reserved_size(&data1, dlimit, &presize))
		return 0;
	if (!gap_description_to_reserved_size(&data1, dlimit, &postsize))
		return 0;

	delta = gap_cells & 1;
	usable = gap_cells - delta;

	if (presize + postsize > usable) {
		/* Trim both gap streams evenly */
		uint32_t rem = presize + postsize - usable;
		uint32_t rem0 = rem >> 1, rem1 = rem - rem0;
		if (presize < rem0) {
			rem1 += rem0 - presize;
			rem0 = presize;
		}
		if (postsize < rem1) {
			rem0 += rem1 - postsize;
			rem1 = postsize;
		}
		presize -= rem0;
		postsize -= rem1;
	}

	if (ipos >= 16 && ipos < gap_cells - 16) {
		*spos = ipos;
		if (*spos < presize)
			*spos = presize;
		if (*spos > usable - postsize)
			*spos = usable - postsize;
	} else
		*spos = presize + (usable - presize - postsize) / 2;

	if (!generate_gap_from_description(g, &data, dlimit, tpos, *spos, 1, context))
		return 0;
	if (delta)
		g->lev[tpos + *spos] = LV_0;
	return generate_gap_from_description(g, &data, dlimit, tpos + *spos + delta, gap_cells - *spos - delta, 0, context);
}

static int generate_block(struct gen *g, const struct ipf_track *t, uint32_t idx, uint32_t ipos, uint32_t size_cells, uint32_t *pos, uint32_t *dpos, uint32_t *gpos, uint32_t *spos, int *context)
{
	const uint8_t *data = t->data;
	const uint8_t *data_end = t->data + t->data_size;
	const uint8_t *thead = data + 32 * idx;
	uint32_t data_cells = get_u32be(thead);
	uint32_t gap_cells = get_u32be(thead + 4);
	uint32_t encoder, flags, gap_type, gtpos;
	int raw, dmb, ok;

	if (gap_cells < 8)
		gap_cells = 0;
	/* +8  gap description offset / data size in bytes (gap type 0)
	 * +12 1 / gap size in bytes (gap type 0)
	 * +16 block encoder: 1 = MFM, 2 = raw cells
	 * +20 flags: bits 0-1 = gap type, bit 2 = data size in bits (DMB)
	 * +24 gap type 0 pattern / speed mask for track type 9
	 * +28 data description offset */
	encoder = get_u32be(thead + 16);
	if (encoder != 1 && encoder != 2)
		return 0;
	raw = encoder == 2;
	flags = g->encoder_type == 1 ? 0 : get_u32be(thead + 20);
	gap_type = flags & 3;
	dmb = (flags & 4) != 0;

	*dpos = *pos;
	*gpos = *dpos + data_cells;
	*pos = *gpos + gap_cells;
	if (*gpos < *dpos || *pos < *gpos || *pos > size_cells)
		return 0;
	/* +8 is an offset only for gap types 1-3 (the CAPS encoder's is a block size) */
	if (get_u32be(thead + 28) > t->data_size || (gap_type && get_u32be(thead + 8) > t->data_size))
		return 0;
	if (!generate_block_data(g, data + get_u32be(thead + 28), data_end, *dpos, *gpos, dmb, raw, context))
		return 0;

	ipos = ipos > *gpos ? ipos - *gpos : 0;
	gtpos = *gpos;
	switch (gap_type) {
	case 0:
		ok = generate_block_gap_0(g, gap_cells, (uint8_t)get_u32be(thead + 24), spos, ipos, &gtpos, context);
		break;
	case 1:
		ok = generate_block_gap_1(g, gap_cells, spos, ipos, data + get_u32be(thead + 8), data_end, gtpos, context);
		break;
	case 2:
		ok = generate_block_gap_2(g, gap_cells, spos, ipos, data + get_u32be(thead + 8), data_end, gtpos, context);
		break;
	case 3:
		ok = generate_block_gap_3(g, gap_cells, spos, ipos, data + get_u32be(thead + 8), data_end, gtpos, context);
		break;
	default:
		ok = 0;
	}
	if (!ok)
		return 0;
	*spos += *gpos;
	return 1;
}

static uint32_t block_compute_real_size(const struct ipf_track *t)
{
	uint32_t size = 0, i;
	const uint8_t *thead = t->data;
	for (i = 0; i != t->block_count; i++) {
		uint32_t data_cells = get_u32be(thead);
		uint32_t gap_cells = get_u32be(thead + 4);
		if (gap_cells < 8)
			gap_cells = 0;
		if (size + data_cells < size || size + data_cells + gap_cells < size + data_cells)
			return 0xffffffff;
		size += data_cells + gap_cells;
		thead += 32;
	}
	return size;
}

static void timing_set(struct gen *g, uint32_t start, uint32_t end, uint16_t time)
{
	uint32_t i;
	for (i = start; i < end; i++)
		g->tim[i] = time;
}

/* The density of copy-protected tracks: the time of their cells by block */
static int generate_timings(struct gen *g, const struct ipf_track *t, uint32_t size_cells, const uint32_t *data_pos, const uint32_t *gap_pos)
{
	uint32_t i, bc = t->block_count;
	timing_set(g, 0, size_cells, NOMINAL_TIME);

	switch (t->type) {
	case 2: /* auto */
		break;
	case 3: /* Copylock Amiga (old) */
		if (bc >= 5) {
			timing_set(g, gap_pos[3], data_pos[4], 1890);
			timing_set(g, data_pos[4], gap_pos[4], 1890);
		}
		if (bc >= 6) {
			timing_set(g, gap_pos[4], data_pos[5], 1990);
			timing_set(g, data_pos[5], gap_pos[5], 1990);
		}
		if (bc >= 7) {
			timing_set(g, gap_pos[5], data_pos[6], 2090);
			timing_set(g, data_pos[6], gap_pos[6], 2090);
		}
		break;
	case 4: /* Copylock Amiga (new) */
		timing_set(g, gap_pos[bc - 1], size_cells, 1890);
		timing_set(g, data_pos[0], gap_pos[0], 1890);
		if (bc >= 2) {
			timing_set(g, gap_pos[0], data_pos[1], 1990);
			timing_set(g, data_pos[1], gap_pos[1], 1990);
		}
		if (bc >= 3) {
			timing_set(g, gap_pos[1], data_pos[2], 2090);
			timing_set(g, data_pos[2], gap_pos[2], 2090);
		}
		break;
	case 5: /* Copylock Atari ST */
		if (bc >= 6)
			timing_set(g, data_pos[5], gap_pos[5], 2100);
		break;
	case 6: /* Speedlock Amiga */
		if (bc >= 2)
			timing_set(g, data_pos[1], gap_pos[1], 2200);
		if (bc >= 3)
			timing_set(g, data_pos[2], gap_pos[2], 1800);
		break;
	case 7: /* Speedlock Amiga (old) */
		if (bc >= 2)
			timing_set(g, data_pos[1], gap_pos[1], 2100);
		break;
	case 8: /* Adam Brierley Amiga */
		if (bc >= 2)
			timing_set(g, data_pos[1], gap_pos[1], 2200);
		if (bc >= 3)
			timing_set(g, data_pos[2], gap_pos[2], 2100);
		if (bc >= 5)
			timing_set(g, data_pos[4], gap_pos[4], 1900);
		if (bc >= 6)
			timing_set(g, data_pos[5], gap_pos[5], 1800);
		if (bc >= 7)
			timing_set(g, data_pos[6], gap_pos[6], 1700);
		break;
	case 9: { /* Adam Brierley, density key: block 0's gap pattern field */
		uint32_t mask = get_u32be(t->data + 24);
		for (i = 1; i < bc; i++)
			timing_set(g, data_pos[i], gap_pos[i], mask & (1u << (i - 1)) ? 1900 : 2100);
		break;
	}
	default:
		return 0;
	}
	return 1;
}

static int image_alloc(struct ipf_image *im, uint32_t cells)
{
	uint8_t *lev = realloc(im->lev, cells);
	uint16_t *tim;
	if (!lev)
		return 0;
	im->lev = lev;
	tim = realloc(im->tim, cells * sizeof(*tim));
	if (!tim)
		return 0;
	im->tim = tim;
	return 1;
}

static int generate_noise(struct ipf_image *im, uint32_t cells)
{
	if (!cells || cells > MAX_TRACK_CELLS)
		cells = NOISE_TRACK_CELLS;
	if (!image_alloc(im, cells))
		return 0;
	memset(im->lev, LV_N, cells);
	im->cells = cells;
	im->splice = -1;
	im->weak = 1;
	im->timed = 0;
	return 1;
}

static int generate_track(struct ipf_image *im, const struct ipf_track *t)
{
	struct gen g;
	uint32_t size_cells, pos = 0, i;
	uint32_t *data_pos = NULL, *gap_pos = NULL, *splice_pos = NULL;
	uint8_t *rlev = NULL;
	uint16_t *rtim = NULL;
	int context = 0, ok = 0;

	if (t->type == 1 || !t->size_cells) /* noise / unformatted */
		return generate_noise(im, t->size_cells);
	if (!t->block_count || t->data_size / 32 < t->block_count)
		return 0;

	/* Too small gaps are ignored, which changes the track's size */
	size_cells = block_compute_real_size(t);
	if (!size_cells || size_cells > MAX_TRACK_CELLS || t->index_cells >= size_cells)
		return 0;
	if (!image_alloc(im, size_cells))
		return 0;
	g.lev = im->lev;
	g.tim = im->tim;
	g.encoder_type = im->encoder_type;
	memset(g.lev, LV_0, size_cells);

	data_pos = calloc(t->block_count + 1, sizeof(*data_pos));
	gap_pos = calloc(t->block_count, sizeof(*gap_pos));
	splice_pos = calloc(t->block_count, sizeof(*splice_pos));
	rlev = malloc(size_cells);
	rtim = malloc(size_cells * sizeof(*rtim));
	if (!data_pos || !gap_pos || !splice_pos || !rlev || !rtim)
		goto out;

	for (i = 0; i != t->block_count; i++) {
		uint32_t ipos = i == t->block_count - 1 ? size_cells - t->index_cells : 0xffffffff;
		if (!generate_block(&g, t, i, ipos, size_cells, &pos, &data_pos[i], &gap_pos[i], &splice_pos[i], &context))
			goto out;
	}
	if (pos != size_cells)
		goto out;
	data_pos[t->block_count] = pos;

	/* The write splice: a few flipped cells, as a real drive leaves */
	for (i = 0; i < 3; i++) {
		uint32_t p = (splice_pos[t->block_count - 1] + i) % size_cells;
		if (g.lev[p] == LV_0)
			g.lev[p] = LV_1;
		else if (g.lev[p] == LV_1)
			g.lev[p] = LV_0;
	}

	if (!generate_timings(&g, t, size_cells, data_pos, gap_pos))
		goto out;

	/* Start at the index */
	for (i = 0; i < size_cells; i++) {
		uint32_t from = (i + size_cells - t->index_cells) % size_cells;
		rlev[i] = g.lev[from];
		rtim[i] = g.tim[from];
	}
	memcpy(im->lev, rlev, size_cells);
	memcpy(im->tim, rtim, size_cells * sizeof(*rtim));

	im->cells = size_cells;
	im->splice = (int)((splice_pos[t->block_count - 1] + t->index_cells) % size_cells);
	im->weak = memchr(im->lev, LV_N, size_cells) != NULL;
	im->timed = 0;
	for (i = 0; i < size_cells && !im->timed; i++)
		im->timed = im->tim[i] != NOMINAL_TIME;
	ok = 1;

out:
	free(data_pos);
	free(gap_pos);
	free(splice_pos);
	free(rlev);
	free(rtim);
	return ok;
}

/* ---------- PUAE's side ---------- */

static int load_track(struct ipf_image *im, int track)
{
	uint32_t cyl = track / 2, head = track & 1, i;
	if (im->cur == track)
		return 1;
	im->cur = -1;
	for (i = 0; i < im->tcount; i++) {
		const struct ipf_track *t = &im->tracks[i];
		if (t->info_set && t->data && t->cylinder == cyl && t->head == head) {
			if (generate_track(im, t)) {
				im->cur = track;
				return 1;
			}
			write_log("IPF: track %d.%d can't be decoded, reads as unformatted\n", cyl, head);
			break;
		}
	}
	/* Not in the image (or broken): unformatted */
	if (!generate_noise(im, 0))
		return 0;
	im->cur = track;
	return 1;
}

/* One revolution of the current track into PUAE's buffers: weak cells read anew */
static void output_revolution(struct ipf_image *im, uae_u16 *mfmbuf, uae_u16 *tracktiming, int *tracklength)
{
	uint32_t i, words = (im->cells + 15) / 16;
	uae_u32 r = 0;
	int rbits = 0;

	for (i = 0; i < words; i++)
		mfmbuf[i] = 0;
	for (i = 0; i < im->cells; i++) {
		int bit = im->lev[i] == LV_1;
		if (im->lev[i] == LV_N) {
			if (!rbits) {
				r = uaerand();
				rbits = 16;
			}
			bit = r & 1;
			r >>= 1;
			rbits--;
		}
		if (bit)
			mfmbuf[i >> 4] |= 0x8000 >> (i & 15);
	}
	*tracklength = im->cells;

	if (!tracktiming)
		return;
	if (!im->timed) {
		tracktiming[0] = 0;
		return;
	}
	for (i = 0; i < (im->cells + 7) / 8; i++) {
		uint32_t j, sum = 0, n = 0;
		for (j = i * 8; j < i * 8 + 8 && j < im->cells; j++, n++)
			sum += im->tim[j];
		tracktiming[i] = (uae_u16)(sum / n / 2);
	}
}

int caps_init(void)
{
	return 1;
}

void caps_unloadimage(int drv)
{
	struct ipf_image *im;
	if (drv < 0 || drv > 3 || !(im = images[drv]))
		return;
	free(im->buf);
	free(im->tracks);
	free(im->lev);
	free(im->tim);
	free(im);
	images[drv] = NULL;
}

int caps_loadimage(struct zfile *zf, int drv, int *num_tracks)
{
	struct ipf_image *im;
	uae_s64 len;

	if (drv < 0 || drv > 3)
		return 0;
	caps_unloadimage(drv);
	zfile_fseek(zf, 0, SEEK_END);
	len = zfile_ftell(zf);
	zfile_fseek(zf, 0, SEEK_SET);
	if (len <= 0 || len > 16 * 1024 * 1024)
		return 0;
	im = calloc(1, sizeof(*im));
	if (!im)
		return 0;
	im->cur = -1;
	im->buf = malloc((size_t)len);
	if (!im->buf || zfile_fread(im->buf, (size_t)len, 1, zf) != 1
		|| !scan_all_tags(im, im->buf, (size_t)len)) {
		write_log("IPF: not a readable IPF image\n");
		free(im->buf);
		free(im->tracks);
		free(im);
		return 0;
	}
	images[drv] = im;
	*num_tracks = (im->max_cylinder - im->min_cylinder + 1) * (im->max_head - im->min_head + 1);
	write_log("IPF: %s encoder, cylinders %u-%u, heads %u-%u\n", im->encoder_type == 1 ? "CAPS" : "SPS",
		im->min_cylinder, im->max_cylinder, im->min_head, im->max_head);
	return 1;
}

int caps_loadrevolution(uae_u16 *mfmbuf, uae_u16 *tracktiming, int drv, int track, int *tracklength, int *nextrev, bool track_access_done)
{
	struct ipf_image *im;
	if (drv < 0 || drv > 3 || !(im = images[drv]) || !load_track(im, track))
		return 0;
	output_revolution(im, mfmbuf, tracktiming, tracklength);
	return 1;
}

int caps_loadtrack(uae_u16 *mfmbuf, uae_u16 *tracktiming, int drv, int track, int *tracklength, int *multirev, int *gapoffset, int *nextrev, bool sametrack)
{
	struct ipf_image *im;
	if (tracktiming)
		tracktiming[0] = 0;
	if (drv < 0 || drv > 3 || !(im = images[drv]) || !load_track(im, track)) {
		*tracklength = 0;
		*multirev = 0;
		*gapoffset = -1;
		return 0;
	}
	output_revolution(im, mfmbuf, tracktiming, tracklength);
	*multirev = im->weak;
	*gapoffset = im->splice;
	return 1;
}

#else /* CAPS */

void caps_dummy(void);
void caps_dummy(void)
{
}

#endif /* CAPS */
