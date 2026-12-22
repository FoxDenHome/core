# mediashrink

Re-encodes films and shows to HEVC (Main 10) where that saves space without a visible
loss. Every Apple TV 4K plays HEVC in hardware, and so does everything we have on Linux.

Only the video changes. Audio (TrueHD Atmos, DTS:X, E-AC-3 Atmos, …), subtitles, fonts,
covers, chapters and tags are copied. HDR10, HDR10+ and Dolby Vision metadata is carried
over. The container and the file name stay the same.

## What happens to a file

1. **Check** (headers and a few frames). Left alone are: AV1 and other codecs that aren't
   worth it, files with few bits per pixel (`--min-bpp`), interlaced video, AVI, files newer
   than 30 days (`--min-age-days`), anything already re-encoded by mediashrink, and the
   Dolby Vision cases below.
2. **Find the setting.** Ten two-second samples are encoded at different qualities. The
   smallest encode within the limits wins. If it doesn't save at least 20%
   (`--min-saving`), the file is left alone.
3. **Encode** the whole film, inject the Dolby Vision and HDR10+ metadata, and mux it with
   everything else from the original, using the original's timestamps.
4. **Verify** against the original, and give up on any difference:
   - every audio, subtitle and other packet has the same bytes and time
   - same streams, order, languages, titles, flags, chapters, attachments
   - same number of video frames at the same times; same size, crop, colours, HDR10
     metadata, closed captions
   - Dolby Vision RPUs and HDR10+ metadata read back identical
   - the quality limits hold over the whole film, not just the samples. If they don't, it
     is encoded again at a better setting, twice at most.
5. **Replace** the original atomically, keeping owner, mode and mtime.

## Quality

Any re-encode loses something; the limits keep it below what is visible. An encode may
score at most 3 VMAF points below a perfect copy of the source (6 points are about one
just-noticeable difference), 99% of the frames at most 6, and must have an XPSNR of at least 40 dB
(luma) and 38 dB (chroma). In practice the finest film grain gets slightly softer when
looking at single pixels. `--max-vmaf-loss 2` is stricter, for less saving. VMAF isn't
made for HDR, which is one reason why XPSNR has to agree.

## Dolby Vision

| Source | |
| --- | --- |
| Profile 8 | Kept as is, RPUs bit by bit |
| Profile 7, minimal enhancement layer (MEL) | Becomes 8.1. The layer is empty, so nothing is lost, and Apple TVs that take profile 8.1 show Dolby Vision instead of HDR10 |
| Profile 7, full enhancement layer (FEL) | Left alone: the layer has picture data that HEVC re-encodes can't keep |
| Two video tracks (enhancement layer in its own track) | Left alone |
| Profile 5, or Dolby Vision in MP4 | Left alone |

## Using it

```sh
mediashrink scan /mnt/zhdd/nas/movies              # what would be tried, from headers only
mediashrink --state ~/ms analyze FILE              # find one file's setting; writes nothing
mediashrink --state ~/ms run --output ~/out FILE   # make the new file, keep the original
systemctl start mediashrink                        # on bengalfox: replaces originals, for weeks
journalctl -fu mediashrink
mediashrink status                                 # as root
```

The service only runs when started by hand. Stopping it is safe at any time: it drops the
films it was working on and goes on with them next time. Decisions are kept in
`/var/lib/mediashrink/state.sqlite`; failed files are tried again on the next start.

The service encodes on the GPU (NVENC) on hosts with an NVIDIA card, so on bengalfox;
`foxDen.services.mediashrink.encoder = "x265"` switches it to the CPU. The command line
defaults to x265: add `--encoder nvenc` to `analyze` and `run` for what the service does.
NVENC encodes much faster, but its files are larger for the same limits, so more films are
left alone. Measuring the quality (VMAF, XPSNR) stays on the CPU and takes most of the time.
A film left alone because of NVENC isn't tried again after switching to x265, as the state
remembers it as skipped.

## Space and getting originals back

- **Snapshots**: sanoid keeps snapshots of `zhdd/ROOT/nas` for up to three months. Until the
  last one with an original is gone, the original still takes its space, *plus* the new
  file's. It's also the easy way to get one back. Snapshots that sanoid didn't make (like
  old `syncoid_*` ones) never expire and keep the space forever.
- **Tapes**: tapemgr stores a file when its mtime is newer than on tape. New files have the
  original's mtime, so the tapes keep the original and nothing is written again. A restore
  from tape brings back the original.
