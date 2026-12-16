#pragma once

#include "esphome/core/component.h"
#include "esphome/core/defines.h"
#include "esphome/core/helpers.h"
#include "esphome/components/sensor/sensor.h"
#include "esphome/components/web_server_base/web_server_base.h"

#include <driver/i2s_std.h>
#include <esp_http_server.h>
#include <freertos/FreeRTOS.h>
#include <freertos/task.h>

#include <atomic>
#include <mutex>
#include <string>
#include <vector>

#include "linescope_dsp.h"

namespace esphome {
namespace linescope {

// One open /scope/stream response. Created on the httpd task, fed and freed by the main loop.
// httpd owns the socket; it tells us the session is gone through free_ctx (`dead`).
struct StreamSession {
  httpd_handle_t hd{nullptr};
  int fd{-1};
  std::atomic<bool> dead{false};
  bool closing{false};      // we asked httpd to close it, waiting for `dead`
  uint32_t decim{1};
  uint64_t cursor{0};       // next raw sample to send
  uint64_t trend_cursor{0};
  uint32_t metrics_seq{0};
  uint32_t stall_since{0};  // millis() when the socket stopped taking data, 0 = flowing
  std::vector<uint8_t> buf;  // pending HTTP chunk
  size_t sent{0};
};

class LineScope : public Component, public AsyncWebHandler {
 public:
  explicit LineScope(web_server_base::WebServerBase *base) : base_(base) {}

  void setup() override;
  void loop() override;
  void dump_config() override;
  float get_setup_priority() const override { return setup_priority::WIFI - 1.0f; }

  // AsyncWebHandler
  bool canHandle(AsyncWebServerRequest *request) const override;
  void handleRequest(AsyncWebServerRequest *request) override;

  // configuration (codegen)
  void set_pins(int mclk, int bclk, int lrclk, int din) {
    this->mclk_pin_ = mclk;
    this->bclk_pin_ = bclk;
    this->lrclk_pin_ = lrclk;
    this->din_pin_ = din;
  }
  void set_sample_rate(uint32_t rate) { this->sample_rate_ = rate; }
  void set_ring_size(uint32_t n) { this->ring_size_ = n; }
  void set_trend_size(uint32_t n) { this->trend_size_ = n; }
  void set_update_interval_s(float s) { this->interval_s_ = s; }
  void set_harmonics(int n) { this->harmonics_ = n; }
  void set_analysis_cycles(int n) { this->analysis_cycles_ = n; }
  void set_page(const uint8_t *data, size_t len) {
    this->page_ = data;
    this->page_len_ = len;
  }
  void set_swap_channels(bool swap) { this->swap_ = swap; }
  void set_capture_seconds(float s) { this->capture_s_ = s; }

  // Snapshot `before_s` seconds of history plus `after_s` seconds still to come (main loop, e.g. from an API
  // action). When it's complete the on_capture callbacks fire and it's downloadable as a WAV from
  // /scope/capture.wav until the next capture replaces it. False if busy or capture isn't available.
  // `reason` (optional, short) ends up in the WAV tags and is passed on to on_capture.
  bool request_capture(float before_s, float after_s, const std::string &reason = "");
  // (capture_id, duration_s, trigger_offset_s, url, reason)
  template<typename F> void add_on_capture_callback(F &&callback) {
    this->capture_callback_.add(std::forward<F>(callback));
  }

  // runtime-adjustable (safe to call from lambdas at any time)
  void set_gain_a(float g);
  void set_gain_b(float g);
  void set_invert_b(bool inv);
  void set_hysteresis(float volts);
  void set_clock_ppm(float ppm);

  float get_gain_a() const { return this->gain_a_; }
  float get_gain_b() const { return this->gain_b_; }
  float get_clock_ppm() const { return this->clock_ppm_; }

  // sensors
  void set_voltage_a_sensor(sensor::Sensor *s) { this->voltage_a_ = s; }
  void set_voltage_b_sensor(sensor::Sensor *s) { this->voltage_b_ = s; }
  void set_voltage_ab_sensor(sensor::Sensor *s) { this->voltage_ab_ = s; }
  void set_vpp_a_sensor(sensor::Sensor *s) { this->vpp_a_ = s; }
  void set_vpp_b_sensor(sensor::Sensor *s) { this->vpp_b_ = s; }
  void set_crest_a_sensor(sensor::Sensor *s) { this->crest_a_ = s; }
  void set_crest_b_sensor(sensor::Sensor *s) { this->crest_b_ = s; }
  void set_cycle_min_a_sensor(sensor::Sensor *s) { this->cycle_min_a_ = s; }
  void set_cycle_min_b_sensor(sensor::Sensor *s) { this->cycle_min_b_ = s; }
  void set_cycle_max_a_sensor(sensor::Sensor *s) { this->cycle_max_a_ = s; }
  void set_cycle_max_b_sensor(sensor::Sensor *s) { this->cycle_max_b_ = s; }
  void set_thd_a_sensor(sensor::Sensor *s) { this->thd_a_ = s; }
  void set_thd_b_sensor(sensor::Sensor *s) { this->thd_b_ = s; }
  void set_frequency_sensor(sensor::Sensor *s) { this->frequency_ = s; }
  void set_phase_sensor(sensor::Sensor *s) { this->phase_ = s; }

 protected:
  static void capture_task_(void *arg);
  void capture_loop_();
  bool start_i2s_();
  void apply_rate_();

  void send_page_(AsyncWebServerRequest *req);
  void send_wave_(AsyncWebServerRequest *req);
  void send_trend_(AsyncWebServerRequest *req);
  void send_metrics_(AsyncWebServerRequest *req);
  void send_capture_(AsyncWebServerRequest *req);
  bool alloc_capture_();
  void service_capture_();
  void start_stream_(AsyncWebServerRequest *req);
  void service_streams_();
  bool flush_stream_(StreamSession *ses);
  void fill_stream_(StreamSession *ses);
  void metrics_json_(std::string &out, const Results &r, float fs) const;
  static void stream_closed_(void *ctx);

  web_server_base::WebServerBase *base_;
  i2s_chan_handle_t rx_{nullptr};
  TaskHandle_t task_{nullptr};
  mutable std::mutex lock_;
  LineDsp dsp_;
  Results latest_;      // last finished interval (guarded by lock_)
  uint32_t published_seq_{0};
  std::atomic<uint32_t> overruns_{0};
  std::atomic<uint32_t> read_errors_{0};
  bool running_{false};

  std::mutex streams_lock_;  // guards streams_ between httpd task (adds) and main loop
  std::vector<StreamSession *> streams_;
  std::vector<int16_t> stream_samples_;  // aligned scratch for fill_stream_ (main loop only)
  std::vector<float> stream_trend_;

  // Capture history: raw ADC frames as packed s24le stereo (a, b), written only by the capture task.
  // hist_total_ is published after the frames are written, so readers can trust everything behind it.
  uint8_t *hist_{nullptr};
  uint32_t hist_frames_{0};
  std::atomic<uint64_t> hist_total_{0};
  // Pending request (main loop only)
  bool cap_pending_{false};
  uint64_t cap_start_{0}, cap_end_{0}, cap_trigger_{0};
  uint32_t cap_next_id_{1};
  std::string cap_reason_;
  // Finished capture as a complete WAV file at cap_buf_ + cap_off_. Guarded by capture_lock_ (httpd task
  // holds it while sending).
  std::mutex capture_lock_;
  uint8_t *cap_buf_{nullptr};
  size_t cap_off_{0}, cap_len_{0};
  uint32_t cap_id_{0};
  CallbackManager<void(uint32_t, float, float, std::string, std::string)> capture_callback_;

  int mclk_pin_{-1}, bclk_pin_{-1}, lrclk_pin_{-1}, din_pin_{-1};
  uint32_t sample_rate_{48000};
  uint32_t ring_size_{16384};
  uint32_t trend_size_{1200};
  float interval_s_{1.0f};
  int harmonics_{25};
  int analysis_cycles_{10};
  bool swap_{false};
  float gain_a_{367.0f}, gain_b_{367.0f};
  bool invert_b_{false};
  float hysteresis_{10.0f};
  float clock_ppm_{0.0f};
  float capture_s_{10.0f};

  const uint8_t *page_{nullptr};
  size_t page_len_{0};

  sensor::Sensor *voltage_a_{nullptr}, *voltage_b_{nullptr}, *voltage_ab_{nullptr};
  sensor::Sensor *vpp_a_{nullptr}, *vpp_b_{nullptr};
  sensor::Sensor *crest_a_{nullptr}, *crest_b_{nullptr};
  sensor::Sensor *cycle_min_a_{nullptr}, *cycle_min_b_{nullptr};
  sensor::Sensor *cycle_max_a_{nullptr}, *cycle_max_b_{nullptr};
  sensor::Sensor *thd_a_{nullptr}, *thd_b_{nullptr};
  sensor::Sensor *frequency_{nullptr}, *phase_{nullptr};
};

}  // namespace linescope
}  // namespace esphome
