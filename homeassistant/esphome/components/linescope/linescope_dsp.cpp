#include "linescope_dsp.h"

#include <cmath>
#include <cstring>
#include <limits>

namespace esphome {
namespace linescope {

static constexpr float NaN = std::numeric_limits<float>::quiet_NaN();
static constexpr double TWO_PI = 6.283185307179586;
// Accept cycles between 45 and 75 Hz; anything else is treated as a resync.
static constexpr float F_MIN = 45.0f;
static constexpr float F_MAX = 75.0f;
// Sync source selection: leg A is preferred. Fall back to B once A has had no crossing for this many
// slowest-possible cycles, and only switch to a leg after it has shown this many good cycles in a row.
static constexpr float SYNC_STALE_CYCLES = 3.0f;
static constexpr int SYNC_SWITCH_RUN = 3;

bool LineDsp::init(float sample_rate, size_t ring_len, size_t trend_len, float *ring_mem_a, float *ring_mem_b,
                   float *trend_mem) {
  if (ring_len == 0 || (ring_len & (ring_len - 1)) != 0)
    return false;
  this->fs_ = sample_rate;
  this->ring_a_ = ring_mem_a;
  this->ring_b_ = ring_mem_b;
  this->ring_len_ = ring_len;
  this->ring_mask_ = ring_len - 1;
  this->trend_ = trend_mem;
  this->trend_len_ = trend_len;
  std::memset(ring_mem_a, 0, ring_len * sizeof(float));
  std::memset(ring_mem_b, 0, ring_len * sizeof(float));
  if (trend_mem != nullptr)
    std::memset(trend_mem, 0, 3 * trend_len * sizeof(float));
  this->last_period_ = sample_rate / 60.0;
  this->reset_interval_acc_();
  this->i_start_ = 0;
  this->i_start_cross_ = -1;
  return true;
}

void LineDsp::set_sample_rate(float fs) {
  // Only used for small clock corrections (ppm); state is kept.
  this->fs_ = fs;
}

void LineDsp::reset_interval_acc_() {
  this->i_sa_ = this->i_sb_ = this->i_sab_ = 0;
  this->i_n_ = 0;
  this->b_sa_ = this->b_sb_ = this->b_sab_ = 0;
  this->b_n_ = 0;
  const float inf = std::numeric_limits<float>::infinity();
  this->i_max_a_ = this->i_max_b_ = this->i_max_ab_ = -inf;
  this->i_min_a_ = this->i_min_b_ = this->i_min_ab_ = inf;
  this->i_cyc_min_a_ = this->i_cyc_min_b_ = this->i_cyc_min_ab_ = inf;
  this->i_cyc_max_a_ = this->i_cyc_max_b_ = this->i_cyc_max_ab_ = -inf;
  this->i_f_min_ = inf;
  this->i_f_max_ = -inf;
  this->i_period_sum_ = 0;
  this->i_cycles_ = 0;
}

void LineDsp::fold_block_() {
  this->i_sa_ += this->b_sa_;
  this->i_sb_ += this->b_sb_;
  this->i_sab_ += this->b_sab_;
  this->i_n_ += this->b_n_;
  this->b_sa_ = this->b_sb_ = this->b_sab_ = 0;
  this->b_n_ = 0;
}

void LineDsp::process(const float *a, const float *b, size_t n) {
  const float ga = this->gain_a_;
  const float gb = this->invert_b_ ? -this->gain_b_ : this->gain_b_;
  const uint64_t timeout = (uint64_t) (this->interval_s_ * this->fs_ * 1.25f) + 1;

  for (size_t i = 0; i < n; i++) {
    const float va = a[i] * ga;
    const float vb = b[i] * gb;
    const uint64_t idx = this->n_;
    this->ring_a_[idx & this->ring_mask_] = va;
    this->ring_b_[idx & this->ring_mask_] = vb;

    this->detect_(0, va, idx);
    this->detect_(1, vb, idx);

    const float vab = va - vb;
    const float sa = va * va, sb = vb * vb, sab = vab * vab;
    this->c_sa_ += sa;
    this->c_sb_ += sb;
    this->c_sab_ += sab;
    this->c_n_++;
    this->b_sa_ += sa;
    this->b_sb_ += sb;
    this->b_sab_ += sab;
    if (++this->b_n_ >= 1024)
      this->fold_block_();

    if (va > this->i_max_a_) this->i_max_a_ = va;
    if (va < this->i_min_a_) this->i_min_a_ = va;
    if (vb > this->i_max_b_) this->i_max_b_ = vb;
    if (vb < this->i_min_b_) this->i_min_b_ = vb;
    if (vab > this->i_max_ab_) this->i_max_ab_ = vab;
    if (vab < this->i_min_ab_) this->i_min_ab_ = vab;

    this->n_++;

    // No lock (or lost lock): close the interval on time so RMS keeps reporting.
    if (this->n_ - this->i_start_ >= timeout)
      this->finalize_interval_((double) this->n_, false);
  }
}

// Rising zero crossing, armed only after going below -hysteresis.
void LineDsp::detect_(int leg, float v, uint64_t idx) {
  Detector &d = this->det_[leg];
  if (v < -this->hyst_)
    d.armed = true;
  if (d.armed && idx > 0 && d.prev < 0.0f && v >= 0.0f) {
    d.armed = false;
    const double pos = (double) (idx - 1) + (double) d.prev / ((double) d.prev - (double) v);
    const double period = pos - d.last;
    d.run = (d.last >= 0 && period >= this->fs_ / F_MAX && period <= this->fs_ / F_MIN) ? d.run + 1 : 0;
    d.last = pos;

    if (leg != this->src_ && d.run >= SYNC_SWITCH_RUN) {
      const Detector &a = this->det_[0];
      const bool a_stale = a.last < 0 || pos - a.last > SYNC_STALE_CYCLES * this->fs_ / F_MIN;
      if (leg == 0 || a_stale)
        this->switch_source_(leg);
    }
    if (leg == this->src_)
      this->on_crossing_(pos);
  }
  d.prev = v;
}

void LineDsp::switch_source_(int leg) {
  // The new leg's crossings are ~180 deg off from the old one's, so the crossing history is useless.
  // Report what we have as an unlocked interval and realign to the new leg's next crossing.
  this->finalize_interval_((double) this->n_, false);
  this->src_ = leg;
  this->last_cross_ = -1;
  this->cross_count_ = 0;
  this->cross_head_ = 0;
  this->consecutive_ = 0;
  this->c_sa_ = this->c_sb_ = this->c_sab_ = 0;
  this->c_n_ = 0;
}

void LineDsp::on_crossing_(double pos) {
  const double period = pos - this->last_cross_;
  const bool valid = this->last_cross_ >= 0 && period >= this->fs_ / F_MAX && period <= this->fs_ / F_MIN;

  this->cross_hist_[this->cross_head_] = pos;
  this->cross_head_ = (this->cross_head_ + 1) % CROSS_HIST;
  if (this->cross_count_ < CROSS_HIST)
    this->cross_count_++;

  if (valid && this->c_n_ > 0) {
    this->consecutive_++;
    this->last_period_ = period;
    const float ra = std::sqrt(this->c_sa_ / this->c_n_);
    const float rb = std::sqrt(this->c_sb_ / this->c_n_);
    const float rab = std::sqrt(this->c_sab_ / this->c_n_);
    const float f = (float) (this->fs_ / period);

    if (this->trend_ != nullptr && this->trend_len_ > 0) {
      this->trend_[this->trend_pos_] = ra;
      this->trend_[this->trend_len_ + this->trend_pos_] = rb;
      this->trend_[2 * this->trend_len_ + this->trend_pos_] = f;
      this->trend_pos_ = (this->trend_pos_ + 1) % this->trend_len_;
      if (this->trend_count_ < this->trend_len_)
        this->trend_count_++;
      this->trend_total_++;
    }

    if (ra < this->i_cyc_min_a_) this->i_cyc_min_a_ = ra;
    if (ra > this->i_cyc_max_a_) this->i_cyc_max_a_ = ra;
    if (rb < this->i_cyc_min_b_) this->i_cyc_min_b_ = rb;
    if (rb > this->i_cyc_max_b_) this->i_cyc_max_b_ = rb;
    if (rab < this->i_cyc_min_ab_) this->i_cyc_min_ab_ = rab;
    if (rab > this->i_cyc_max_ab_) this->i_cyc_max_ab_ = rab;
    if (f < this->i_f_min_) this->i_f_min_ = f;
    if (f > this->i_f_max_) this->i_f_max_ = f;
    this->i_period_sum_ += period;
    this->i_cycles_++;
  } else {
    this->consecutive_ = 0;
  }
  this->c_sa_ = this->c_sb_ = this->c_sab_ = 0;
  this->c_n_ = 0;
  this->last_cross_ = pos;

  if (this->i_start_cross_ < 0) {
    // Align the interval to this crossing (drop the unaligned partial interval).
    this->reset_interval_acc_();
    this->i_start_ = this->n_;
    this->i_start_cross_ = pos;
  } else if (pos - this->i_start_cross_ >= this->interval_s_ * this->fs_) {
    this->finalize_interval_(pos, true);
  }
}

static void fill_leg(LegStats &leg, double sum_sq, uint64_t n, float vmax, float vmin, float cyc_min, float cyc_max,
                     uint32_t cycles) {
  leg.rms = (float) std::sqrt(sum_sq / (double) n);
  leg.peak_pos = vmax;
  leg.peak_neg = vmin;
  leg.vpp = vmax - vmin;
  const float pk = std::fabs(vmax) > std::fabs(vmin) ? std::fabs(vmax) : std::fabs(vmin);
  leg.crest = leg.rms > 0 ? pk / leg.rms : NaN;
  leg.rms_cycle_min = cycles > 0 ? cyc_min : NaN;
  leg.rms_cycle_max = cycles > 0 ? cyc_max : NaN;
  leg.fundamental = NaN;
  leg.thd = NaN;
  for (float &h : leg.harmonics)
    h = NaN;
}

void LineDsp::finalize_interval_(double end_pos, bool have_cycles) {
  this->fold_block_();
  if (this->i_n_ > 0) {
    Results &r = this->results_;
    const uint32_t cyc = this->i_cycles_;
    fill_leg(r.a, this->i_sa_, this->i_n_, this->i_max_a_, this->i_min_a_, this->i_cyc_min_a_, this->i_cyc_max_a_, cyc);
    fill_leg(r.b, this->i_sb_, this->i_n_, this->i_max_b_, this->i_min_b_, this->i_cyc_min_b_, this->i_cyc_max_b_, cyc);
    fill_leg(r.ab, this->i_sab_, this->i_n_, this->i_max_ab_, this->i_min_ab_, this->i_cyc_min_ab_,
             this->i_cyc_max_ab_, cyc);
    r.cycles = cyc;
    r.locked = have_cycles && cyc >= 2;
    r.sync_b = this->src_ == 1;
    r.frequency = cyc > 0 ? (float) (cyc * (double) this->fs_ / this->i_period_sum_) : NaN;
    r.freq_cycle_min = cyc > 0 ? this->i_f_min_ : NaN;
    r.freq_cycle_max = cyc > 0 ? this->i_f_max_ : NaN;
    r.phase_ab = NaN;
    if (r.locked && this->consecutive_ >= 1)
      this->analyze_harmonics_();
    r.seq++;
    this->results_new_ = true;
  }
  this->reset_interval_acc_();
  this->i_start_ = this->n_;
  this->i_start_cross_ = have_cycles ? end_pos : -1;
}

// Single-bin DFTs at h * f0 over an integer number of cycles of the measured fundamental.
void LineDsp::analyze_harmonics_() {
  int k = this->analysis_cycles_;
  if (k > this->consecutive_)
    k = this->consecutive_;
  if (k > this->cross_count_ - 1)
    k = this->cross_count_ - 1;
  const int last = (this->cross_head_ + CROSS_HIST - 1) % CROSS_HIST;
  double start = 0, end = this->cross_hist_[last];
  // Shrink until the span fits in the ring with some margin.
  for (; k >= 1; k--) {
    start = this->cross_hist_[(last - k + CROSS_HIST) % CROSS_HIST];
    if ((double) this->n_ - start < (double) this->ring_len_ - 4)
      break;
  }
  if (k < 1)
    return;

  const double span = end - start;
  const double period = span / k;
  const uint64_t i0 = (uint64_t) std::ceil(start);
  size_t n = (size_t) std::llround(span);
  if (i0 + n > this->n_ + 1)
    n = (size_t) (this->n_ + 1 - i0);
  if (n < 16)
    return;

  Results &r = this->results_;
  float re_a[MAX_HARMONICS], im_a[MAX_HARMONICS], re_b[MAX_HARMONICS], im_b[MAX_HARMONICS];
  const int nh = this->n_harm_;
  static constexpr size_t RESYNC = 256;  // re-seed the rotating phasor to bound float drift

  for (int h = 1; h <= nh; h++) {
    const double w = TWO_PI * h / period;
    const float cw = (float) std::cos(w), sw = (float) std::sin(w);
    float sar = 0, sai = 0, sbr = 0, sbi = 0;
    float pr = 1, pi = 0;  // e^{-j w m}
    for (size_t m = 0; m < n; m++) {
      if ((m % RESYNC) == 0 && m != 0) {
        const double ph = w * (double) m;
        pr = (float) std::cos(ph);
        pi = (float) -std::sin(ph);
      }
      const float xa = this->ring_at_(this->ring_a_, i0 + m);
      const float xb = this->ring_at_(this->ring_b_, i0 + m);
      sar += xa * pr;
      sai += xa * pi;
      sbr += xb * pr;
      sbi += xb * pi;
      // multiply phasor by e^{-j w}
      const float npr = pr * cw + pi * sw;
      const float npi = pi * cw - pr * sw;
      pr = npr;
      pi = npi;
    }
    re_a[h - 1] = sar;
    im_a[h - 1] = sai;
    re_b[h - 1] = sbr;
    im_b[h - 1] = sbi;
  }

  const float scale = (float) (std::sqrt(2.0) / (double) n);  // |X| -> RMS amplitude
  auto finish = [&](LegStats &leg, const float *re, const float *im) {
    const float f1 = std::sqrt(re[0] * re[0] + im[0] * im[0]) * scale;
    leg.fundamental = f1;
    double hsum = 0;
    for (int h = 0; h < MAX_HARMONICS; h++) {
      if (h >= nh || f1 <= 0) {
        leg.harmonics[h] = NaN;
        continue;
      }
      const float mag = std::sqrt(re[h] * re[h] + im[h] * im[h]) * scale;
      leg.harmonics[h] = 100.0f * mag / f1;
      if (h >= 1)
        hsum += (double) mag * mag;
    }
    leg.thd = f1 > 0 ? (float) (100.0 * std::sqrt(hsum) / f1) : NaN;
  };
  finish(r.a, re_a, im_a);
  finish(r.b, re_b, im_b);
  float re_ab[MAX_HARMONICS], im_ab[MAX_HARMONICS];
  for (int h = 0; h < nh; h++) {
    re_ab[h] = re_a[h] - re_b[h];
    im_ab[h] = im_a[h] - im_b[h];
  }
  finish(r.ab, re_ab, im_ab);

  if (r.a.fundamental > 0 && r.b.fundamental > 0) {
    double d = std::atan2((double) im_b[0], (double) re_b[0]) - std::atan2((double) im_a[0], (double) re_a[0]);
    d = d * 360.0 / TWO_PI;
    while (d <= -180.0) d += 360.0;
    while (d > 180.0) d -= 360.0;
    r.phase_ab = (float) d;
  }
}

bool LineDsp::take_results(Results &out) {
  if (!this->results_new_)
    return false;
  out = this->results_;
  this->results_new_ = false;
  return true;
}

void LineDsp::snapshot(float cycles, size_t max_points, Wave &out) const {
  out.seq = this->results_.seq;
  out.a.clear();
  out.b.clear();
  out.triggered = false;
  out.sync_b = this->src_ == 1;
  out.t0 = 0;
  if (this->n_ < 2 || max_points == 0)
    return;

  double window = (double) cycles * this->last_period_;
  if (window < 2)
    window = 2;
  uint64_t len = (uint64_t) std::ceil(window);
  const uint64_t cap = this->ring_len_ - 2;
  if (len > cap)
    len = cap;
  if (len > this->n_)
    len = this->n_;

  const uint64_t newest = this->n_ - 1;
  const uint64_t oldest = this->n_ > cap ? this->n_ - cap : 0;
  uint64_t s = newest + 1 - len;  // free-run default

  // Lock is "fresh" if the last crossing is within a few cycles.
  const bool fresh = this->last_cross_ >= 0 && ((double) newest - this->last_cross_) < 4.0 * this->fs_ / F_MIN;
  if (fresh && this->cross_count_ > 0) {
    for (int j = 0; j < this->cross_count_; j++) {
      const double c = this->cross_hist_[(this->cross_head_ - 1 - j + 2 * CROSS_HIST) % CROSS_HIST];
      const uint64_t cs = (uint64_t) std::ceil(c);
      if (cs < oldest)
        break;
      if (cs + len - 1 <= newest) {
        s = cs;
        out.triggered = true;
        out.t0 = (float) (((double) cs - c) / this->fs_);
        break;
      }
    }
  }

  const uint64_t step = (len + max_points - 1) / max_points;
  const size_t count = (size_t) (len / step);
  out.dt = (float) ((double) step / this->fs_);
  out.a.resize(count);
  out.b.resize(count);
  for (size_t k = 0; k < count; k++) {
    out.a[k] = this->ring_at_(this->ring_a_, s + k * step);
    out.b[k] = this->ring_at_(this->ring_b_, s + k * step);
  }
}

void LineDsp::trend(Trend &out) const {
  const size_t cnt = this->trend_count_;
  out.rms_a.resize(cnt);
  out.rms_b.resize(cnt);
  out.freq.resize(cnt);
  if (cnt == 0 || this->trend_ == nullptr)
    return;
  const size_t first = (this->trend_pos_ + this->trend_len_ - cnt) % this->trend_len_;
  for (size_t k = 0; k < cnt; k++) {
    const size_t p = (first + k) % this->trend_len_;
    out.rms_a[k] = this->trend_[p];
    out.rms_b[k] = this->trend_[this->trend_len_ + p];
    out.freq[k] = this->trend_[2 * this->trend_len_ + p];
  }
}

size_t LineDsp::read_stream(uint64_t &from, uint32_t decim, float scale, int16_t *out, size_t max_points,
                            bool &gap) const {
  if (decim == 0)
    decim = 1;
  // Keep a little slack so a reader never races the oldest slot.
  const uint64_t keep = this->ring_len_ - 64;
  const uint64_t oldest = this->n_ > keep ? this->n_ - keep : 0;
  if (from < oldest) {
    from = oldest;
    gap = true;
  }
  if (from > this->n_)
    from = this->n_;
  size_t avail = (size_t) ((this->n_ - from) / decim);
  if (avail > max_points)
    avail = max_points;
  const float k = 1.0f / (scale * (float) decim);
  auto q = [](float v) -> int16_t {
    if (v > 32767.0f)
      return 32767;
    if (v < -32767.0f)
      return -32767;
    return (int16_t) std::lround(v);
  };
  for (size_t p = 0; p < avail; p++) {
    float sa = 0, sb = 0;
    for (uint32_t j = 0; j < decim; j++) {
      sa += this->ring_at_(this->ring_a_, from + j);
      sb += this->ring_at_(this->ring_b_, from + j);
    }
    out[2 * p] = q(sa * k);
    out[2 * p + 1] = q(sb * k);
    from += decim;
  }
  return avail;
}

size_t LineDsp::read_trend(uint64_t &from, float *out, size_t max_entries) const {
  if (this->trend_ == nullptr || this->trend_len_ == 0)
    return 0;
  const uint64_t oldest = this->trend_total_ - this->trend_count_;
  if (from < oldest)
    from = oldest;
  size_t cnt = (size_t) (this->trend_total_ - from);
  if (cnt > max_entries)
    cnt = max_entries;
  // trend_pos_ is the slot of entry number trend_total_
  const size_t back = (size_t) (this->trend_total_ - from);
  size_t p = (this->trend_pos_ + this->trend_len_ - back) % this->trend_len_;
  for (size_t k = 0; k < cnt; k++) {
    out[3 * k] = this->trend_[p];
    out[3 * k + 1] = this->trend_[this->trend_len_ + p];
    out[3 * k + 2] = this->trend_[2 * this->trend_len_ + p];
    p = (p + 1) % this->trend_len_;
  }
  from += cnt;
  return cnt;
}

}  // namespace linescope
}  // namespace esphome
