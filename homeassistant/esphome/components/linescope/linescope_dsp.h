#pragma once
// Platform-independent signal processing for linescope.
// No ESPHome / ESP-IDF dependencies so it can be unit-tested on a PC.
// Not thread-safe: the owner serializes access.

#include <cstddef>
#include <cstdint>
#include <vector>

namespace esphome {
namespace linescope {

static constexpr int MAX_HARMONICS = 25;  // H1..H25

struct LegStats {
  float rms{0};        // V RMS over the interval
  float peak_pos{0};   // most positive sample (V)
  float peak_neg{0};   // most negative sample (V)
  float vpp{0};        // peak_pos - peak_neg
  float crest{0};      // max(|peak|) / rms
  float rms_cycle_min{0};  // lowest single-cycle RMS in the interval
  float rms_cycle_max{0};  // highest single-cycle RMS in the interval
  float fundamental{0};    // RMS of the 60 Hz component
  float thd{0};            // % of fundamental, H2..Hn
  float harmonics[MAX_HARMONICS]{};  // H1..Hn as % of fundamental (H1 = 100)
};

struct Results {
  uint32_t seq{0};
  bool locked{false};   // zero-crossing lock on the sync leg
  bool sync_b{false};   // sync leg for this interval: false = A (L1), true = B (L2, fallback when A is absent)
  float frequency{0};   // Hz, NaN if not locked
  float freq_cycle_min{0};
  float freq_cycle_max{0};
  float phase_ab{0};    // degrees, B fundamental relative to A, NaN if not locked
  uint32_t cycles{0};   // complete cycles in the interval
  LegStats a, b, ab;    // ab = A - B (leg-to-leg, ~240 V)
};

struct Wave {
  uint32_t seq{0};
  float dt{0};          // seconds per point
  float t0{0};          // time of first point after the trigger crossing (s, 0 <= t0 < dt)
  bool triggered{false};
  bool sync_b{false};   // triggered on leg B instead of A
  std::vector<float> a, b;
};

struct Trend {
  std::vector<float> rms_a, rms_b, freq;  // oldest -> newest, one entry per cycle
};

class LineDsp {
 public:
  // ring_len must be a power of two.
  bool init(float sample_rate, size_t ring_len, size_t trend_len, float *ring_mem_a, float *ring_mem_b,
            float *trend_mem);

  void set_sample_rate(float fs);
  float get_sample_rate() const { return this->fs_; }
  void set_gain_a(float g) { this->gain_a_ = g; }
  void set_gain_b(float g) { this->gain_b_ = g; }
  void set_invert_b(bool inv) { this->invert_b_ = inv; }
  void set_hysteresis(float volts) { this->hyst_ = volts; }
  void set_interval(float seconds) { this->interval_s_ = seconds; }
  void set_harmonics(int n) { this->n_harm_ = n < 1 ? 1 : (n > MAX_HARMONICS ? MAX_HARMONICS : n); }
  void set_analysis_cycles(int n) { this->analysis_cycles_ = n < 1 ? 1 : n; }

  // Feed samples normalized to [-1, 1) (ADC full scale).
  void process(const float *a, const float *b, size_t n);

  // True once per finished interval; copies the results.
  bool take_results(Results &out);
  const Results &last_results() const { return this->results_; }

  // Triggered snapshot of the most recent `cycles` cycles, at most max_points per channel.
  void snapshot(float cycles, size_t max_points, Wave &out) const;
  void trend(Trend &out) const;
  uint64_t samples_total() const { return this->n_; }
  bool sync_b() const { return this->src_ == 1; }

  // Live streaming. `from` is a cursor owned by the caller; both calls advance it.
  // Box-averages `decim` samples per point, scales to int16 (volts / scale) interleaved a,b, at most
  // max_points points. If `from` already fell out of the ring it jumps forward and sets `gap`.
  size_t read_stream(uint64_t &from, uint32_t decim, float scale, int16_t *out, size_t max_points, bool &gap) const;
  // New per-cycle trend entries since `from` (interleaved rms_a, rms_b, freq), at most max_entries.
  size_t read_trend(uint64_t &from, float *out, size_t max_entries) const;

 protected:
  void detect_(int leg, float v, uint64_t idx);
  void switch_source_(int leg);
  void on_crossing_(double pos);
  void finalize_interval_(double end_pos, bool have_cycles);
  void analyze_harmonics_();
  void reset_interval_acc_();
  float ring_at_(const float *ring, uint64_t idx) const { return ring[idx & this->ring_mask_]; }

  // configuration
  float fs_{48000};
  float gain_a_{1}, gain_b_{1};
  bool invert_b_{false};
  float hyst_{10};
  float interval_s_{1};
  int n_harm_{MAX_HARMONICS};
  int analysis_cycles_{10};

  // buffers
  float *ring_a_{nullptr}, *ring_b_{nullptr};
  size_t ring_len_{0};
  uint64_t ring_mask_{0};
  float *trend_{nullptr};  // 3 * trend_len: rms_a, rms_b, freq
  size_t trend_len_{0}, trend_pos_{0}, trend_count_{0};
  uint64_t trend_total_{0};  // entries ever written

  // running state
  uint64_t n_{0};          // total samples processed (index of next sample)
  // Rising zero-crossing detector, one per leg. Only the sync source drives the cycle/interval logic;
  // the other one just tracks whether that leg has a usable signal.
  struct Detector {
    float prev{0};
    bool armed{false};
    double last{-1};  // last crossing position (samples)
    int run{0};       // consecutive crossings with a plausible period
  };
  Detector det_[2];
  int src_{0};             // sync leg: 0 = A, 1 = B
  double last_cross_{-1};  // last crossing of the sync leg
  static constexpr int CROSS_HIST = 64;
  double cross_hist_[CROSS_HIST]{};
  int cross_count_{0};     // total valid entries (capped at CROSS_HIST)
  int cross_head_{0};      // next write slot
  int consecutive_{0};     // consecutive valid cycles ending at the last crossing
  double last_period_{0};  // samples, last valid cycle

  // per-cycle accumulators
  // float sums are fine for one cycle (~1000 samples); ESP32 FPU is single precision
  float c_sa_{0}, c_sb_{0}, c_sab_{0};
  uint32_t c_n_{0};
  // short float block sums, folded into the double interval sums regularly
  float b_sa_{0}, b_sb_{0}, b_sab_{0};
  uint32_t b_n_{0};
  void fold_block_();

  // per-interval accumulators
  uint64_t i_start_{0};
  double i_start_cross_{-1};
  double i_sa_{0}, i_sb_{0}, i_sab_{0};
  uint64_t i_n_{0};
  float i_max_a_, i_min_a_, i_max_b_, i_min_b_, i_max_ab_, i_min_ab_;
  float i_cyc_min_a_, i_cyc_max_a_, i_cyc_min_b_, i_cyc_max_b_, i_cyc_min_ab_, i_cyc_max_ab_;
  float i_f_min_, i_f_max_;
  double i_period_sum_{0};
  uint32_t i_cycles_{0};

  Results results_;
  bool results_new_{false};
};

}  // namespace linescope
}  // namespace esphome
