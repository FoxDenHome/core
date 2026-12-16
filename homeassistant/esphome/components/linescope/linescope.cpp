#include "linescope.h"

#include "esphome/core/application.h"
#include "esphome/core/hal.h"
#include "esphome/core/log.h"
#include "esphome/components/network/util.h"

#include <esp_heap_caps.h>
#include <lwip/sockets.h>

#include <algorithm>
#include <cerrno>

#include <cmath>
#include <cstdlib>
#include <cstring>
#include <string>
#include <vector>

namespace esphome {
namespace linescope {

static const char *const TAG = "linescope";
static constexpr size_t FRAMES_PER_READ = 480;  // 10 ms at 48 kHz
static constexpr size_t MAX_STREAMS = 3;
static constexpr size_t STREAM_MAX_POINTS = 2048;   // per message; plenty of headroom at 48 kHz / 60 Hz loop
static constexpr size_t STREAM_MAX_TREND = 1200;
static constexpr uint32_t STREAM_STALL_MS = 5000;   // close a stream whose socket accepted nothing for this long
static constexpr size_t FRAME_BYTES = 6;            // capture history: s24le a + s24le b
static constexpr float HIST_SLACK_S = 2.0f;         // history kept beyond capture_s_, time to copy a finished capture
static constexpr float HIST_GUARD_S = 0.25f;        // never copy frames this close to being overwritten
static constexpr size_t WAV_HEAD_MAX = 512;         // room reserved in front of the capture for the WAV header
static constexpr size_t MAX_REASON = 64;            // capture reason, keeps the WAV header under WAV_HEAD_MAX

// Stream message magics ("LSH1", "LSS1", "LST2", "LSM1" little endian)
static constexpr uint32_t MSG_HELLO = 0x3148534C;
static constexpr uint32_t MSG_SAMPLES = 0x3153534C;
static constexpr uint32_t MSG_TREND = 0x3254534C;
static constexpr uint32_t MSG_METRICS = 0x314D534C;

// ---------------------------------------------------------------------------
// setup / I2S
// ---------------------------------------------------------------------------

static float *alloc_floats(size_t n) {
  // Prefer PSRAM for the big buffers, fall back to internal RAM.
  auto *p = static_cast<float *>(heap_caps_malloc(n * sizeof(float), MALLOC_CAP_SPIRAM | MALLOC_CAP_8BIT));
  if (p == nullptr)
    p = static_cast<float *>(heap_caps_malloc(n * sizeof(float), MALLOC_CAP_8BIT));
  return p;
}

static bool IRAM_ATTR on_recv_overflow(i2s_chan_handle_t handle, i2s_event_data_t *event, void *user_ctx) {
  auto *counter = static_cast<std::atomic<uint32_t> *>(user_ctx);
  counter->fetch_add(1, std::memory_order_relaxed);
  return false;
}

void LineScope::setup() {
  float *ra = alloc_floats(this->ring_size_);
  float *rb = alloc_floats(this->ring_size_);
  float *tr = alloc_floats(3 * this->trend_size_);
  if (ra == nullptr || rb == nullptr || tr == nullptr) {
    ESP_LOGE(TAG, "Out of memory for sample buffers (ring_size=%u)", (unsigned) this->ring_size_);
    this->mark_failed();
    return;
  }
  {
    std::lock_guard<std::mutex> guard(this->lock_);
    this->dsp_.init((float) this->sample_rate_ * (1.0f + this->clock_ppm_ * 1e-6f), this->ring_size_,
                    this->trend_size_, ra, rb, tr);
    this->dsp_.set_gain_a(this->gain_a_);
    this->dsp_.set_gain_b(this->gain_b_);
    this->dsp_.set_invert_b(this->invert_b_);
    this->dsp_.set_hysteresis(this->hysteresis_);
    this->dsp_.set_interval(this->interval_s_);
    this->dsp_.set_harmonics(this->harmonics_);
    this->dsp_.set_analysis_cycles(this->analysis_cycles_);
  }

  if (this->capture_s_ > 0 && !this->alloc_capture_())
    ESP_LOGW(TAG, "Not enough memory for a %.1f s capture buffer, captures disabled", this->capture_s_);

  if (!this->start_i2s_()) {
    this->mark_failed();
    return;
  }

  const BaseType_t core = portNUM_PROCESSORS > 1 ? 1 : 0;
  if (xTaskCreatePinnedToCore(&LineScope::capture_task_, "linescope", 12288, this, 5, &this->task_, core) !=
      pdPASS) {
    ESP_LOGE(TAG, "Could not start capture task");
    this->mark_failed();
    return;
  }
  this->running_ = true;

  this->base_->init();
  this->base_->add_handler(this);
}

bool LineScope::alloc_capture_() {
  // Both buffers only make sense in PSRAM (10 s is ~2.9 MB each), so don't fall back to internal RAM.
  const auto frames = (uint32_t) std::lround((this->capture_s_ + HIST_SLACK_S) * (float) this->sample_rate_);
  const size_t cap_frames = (size_t) std::lround(this->capture_s_ * (float) this->sample_rate_);
  auto *hist = static_cast<uint8_t *>(heap_caps_malloc((size_t) frames * FRAME_BYTES, MALLOC_CAP_SPIRAM));
  auto *cap = static_cast<uint8_t *>(heap_caps_malloc(WAV_HEAD_MAX + cap_frames * FRAME_BYTES, MALLOC_CAP_SPIRAM));
  if (hist == nullptr || cap == nullptr) {
    heap_caps_free(hist);
    heap_caps_free(cap);
    return false;
  }
  this->hist_frames_ = frames;
  this->cap_buf_ = cap;
  this->hist_ = hist;  // capture task isn't running yet
  return true;
}

bool LineScope::start_i2s_() {
  i2s_chan_config_t chan_cfg = I2S_CHANNEL_DEFAULT_CONFIG(I2S_NUM_AUTO, I2S_ROLE_MASTER);
  chan_cfg.dma_desc_num = 8;
  chan_cfg.dma_frame_num = FRAMES_PER_READ;
  esp_err_t err = i2s_new_channel(&chan_cfg, nullptr, &this->rx_);
  if (err != ESP_OK) {
    ESP_LOGE(TAG, "i2s_new_channel failed: %s", esp_err_to_name(err));
    return false;
  }

  // PCM1808: slave mode (MD0=MD1=0), I2S format (FMT=0), 24-bit data in 32-bit slots,
  // MCLK = 256 fs, BCK = 64 fs.
  i2s_std_config_t cfg = {
      .clk_cfg = I2S_STD_CLK_DEFAULT_CONFIG(this->sample_rate_),
      .slot_cfg = I2S_STD_PHILIPS_SLOT_DEFAULT_CONFIG(I2S_DATA_BIT_WIDTH_32BIT, I2S_SLOT_MODE_STEREO),
      .gpio_cfg =
          {
              .mclk = (gpio_num_t) this->mclk_pin_,
              .bclk = (gpio_num_t) this->bclk_pin_,
              .ws = (gpio_num_t) this->lrclk_pin_,
              .dout = I2S_GPIO_UNUSED,
              .din = (gpio_num_t) this->din_pin_,
              .invert_flags =
                  {
                      .mclk_inv = false,
                      .bclk_inv = false,
                      .ws_inv = false,
                  },
          },
  };
  cfg.clk_cfg.mclk_multiple = I2S_MCLK_MULTIPLE_256;
#if SOC_I2S_SUPPORTS_APLL
  cfg.clk_cfg.clk_src = I2S_CLK_SRC_APLL;  // classic ESP32: cleaner, exact audio clocks
#endif

  err = i2s_channel_init_std_mode(this->rx_, &cfg);
  if (err != ESP_OK) {
    ESP_LOGE(TAG, "i2s_channel_init_std_mode failed: %s", esp_err_to_name(err));
    return false;
  }
  i2s_event_callbacks_t cbs = {};
  cbs.on_recv_q_ovf = on_recv_overflow;
  i2s_channel_register_event_callback(this->rx_, &cbs, &this->overruns_);

  err = i2s_channel_enable(this->rx_);
  if (err != ESP_OK) {
    ESP_LOGE(TAG, "i2s_channel_enable failed: %s", esp_err_to_name(err));
    return false;
  }
  return true;
}

void LineScope::capture_task_(void *arg) {
  static_cast<LineScope *>(arg)->capture_loop_();
  vTaskDelete(nullptr);
}

void LineScope::capture_loop_() {
  static int32_t raw[FRAMES_PER_READ * 2];  // single capture task, keep it off the stack
  float fa[FRAMES_PER_READ], fb[FRAMES_PER_READ];
  constexpr float NORM = 1.0f / 2147483648.0f;  // 24-bit sample left-justified in a 32-bit slot

  while (true) {
    size_t got = 0;
    esp_err_t err = i2s_channel_read(this->rx_, raw, sizeof(raw), &got, pdMS_TO_TICKS(500));
    if (err != ESP_OK && got == 0) {
      this->read_errors_.fetch_add(1, std::memory_order_relaxed);
      continue;
    }
    const size_t frames = got / (2 * sizeof(int32_t));
    for (size_t i = 0; i < frames; i++) {
      const float l = (float) raw[2 * i] * NORM;
      const float r = (float) raw[2 * i + 1] * NORM;
      fa[i] = this->swap_ ? r : l;
      fb[i] = this->swap_ ? l : r;
    }
    if (this->hist_ != nullptr) {
      // Keep the raw 24 bits (before gain/invert) so captures are exact ADC data.
      const uint64_t total = this->hist_total_.load(std::memory_order_relaxed);
      size_t pos = total % this->hist_frames_;
      for (size_t i = 0; i < frames; i++) {
        const int32_t a = this->swap_ ? raw[2 * i + 1] : raw[2 * i];
        const int32_t b = this->swap_ ? raw[2 * i] : raw[2 * i + 1];
        uint8_t *p = this->hist_ + pos * FRAME_BYTES;
        p[0] = a >> 8;
        p[1] = a >> 16;
        p[2] = a >> 24;
        p[3] = b >> 8;
        p[4] = b >> 16;
        p[5] = b >> 24;
        if (++pos == this->hist_frames_)
          pos = 0;
      }
      this->hist_total_.store(total + frames, std::memory_order_release);
    }
    std::lock_guard<std::mutex> guard(this->lock_);
    this->dsp_.process(fa, fb, frames);
    this->dsp_.take_results(this->latest_);
  }
}

// ---------------------------------------------------------------------------
// runtime settings
// ---------------------------------------------------------------------------

void LineScope::set_gain_a(float g) {
  std::lock_guard<std::mutex> guard(this->lock_);
  this->gain_a_ = g;
  this->dsp_.set_gain_a(g);
}
void LineScope::set_gain_b(float g) {
  std::lock_guard<std::mutex> guard(this->lock_);
  this->gain_b_ = g;
  this->dsp_.set_gain_b(g);
}
void LineScope::set_invert_b(bool inv) {
  std::lock_guard<std::mutex> guard(this->lock_);
  this->invert_b_ = inv;
  this->dsp_.set_invert_b(inv);
}
void LineScope::set_hysteresis(float volts) {
  std::lock_guard<std::mutex> guard(this->lock_);
  this->hysteresis_ = volts;
  this->dsp_.set_hysteresis(volts);
}
void LineScope::set_clock_ppm(float ppm) {
  std::lock_guard<std::mutex> guard(this->lock_);
  this->clock_ppm_ = ppm;
  this->dsp_.set_sample_rate((float) this->sample_rate_ * (1.0f + ppm * 1e-6f));
}

// ---------------------------------------------------------------------------
// main loop: publish sensors
// ---------------------------------------------------------------------------

static void pub(sensor::Sensor *s, float v) {
  if (s != nullptr)
    s->publish_state(v);
}

void LineScope::loop() {
  if (!this->running_)
    return;
  this->service_streams_();
  this->service_capture_();
  Results r;
  {
    std::lock_guard<std::mutex> guard(this->lock_);
    if (this->latest_.seq == this->published_seq_)
      return;
    r = this->latest_;
    this->published_seq_ = r.seq;
  }
  pub(this->voltage_a_, r.a.rms);
  pub(this->voltage_b_, r.b.rms);
  pub(this->voltage_ab_, r.ab.rms);
  pub(this->vpp_a_, r.a.vpp);
  pub(this->vpp_b_, r.b.vpp);
  pub(this->crest_a_, r.a.crest);
  pub(this->crest_b_, r.b.crest);
  pub(this->cycle_min_a_, r.a.rms_cycle_min);
  pub(this->cycle_min_b_, r.b.rms_cycle_min);
  pub(this->cycle_max_a_, r.a.rms_cycle_max);
  pub(this->cycle_max_b_, r.b.rms_cycle_max);
  pub(this->thd_a_, r.a.thd);
  pub(this->thd_b_, r.b.thd);
  pub(this->frequency_, r.frequency);
  pub(this->phase_, r.phase_ab);
}

void LineScope::dump_config() {
  ESP_LOGCONFIG(TAG, "Line scope (PCM1808):");
  ESP_LOGCONFIG(TAG, "  Pins: MCLK=%d BCLK=%d LRCLK=%d DIN=%d", this->mclk_pin_, this->bclk_pin_, this->lrclk_pin_,
                this->din_pin_);
  ESP_LOGCONFIG(TAG, "  Sample rate: %u Hz (clock correction %.2f ppm)", (unsigned) this->sample_rate_,
                this->clock_ppm_);
  ESP_LOGCONFIG(TAG, "  Gain A/B: %.3f / %.3f V per full scale, invert B: %s", this->gain_a_, this->gain_b_,
                YESNO(this->invert_b_));
  ESP_LOGCONFIG(TAG, "  Ring: %u samples, trend: %u cycles, interval: %.2f s", (unsigned) this->ring_size_,
                (unsigned) this->trend_size_, this->interval_s_);
  if (this->hist_ != nullptr) {
    ESP_LOGCONFIG(TAG, "  Capture: up to %.1f s, download at /scope/capture.wav", this->capture_s_);
  } else {
    ESP_LOGCONFIG(TAG, "  Capture: disabled");
  }
  ESP_LOGCONFIG(TAG, "  Web UI: /scope");
  if (this->is_failed())
    ESP_LOGE(TAG, "  Setup FAILED");
}

// ---------------------------------------------------------------------------
// web
// ---------------------------------------------------------------------------

bool LineScope::canHandle(AsyncWebServerRequest *request) const {
  if (request->method() != HTTP_GET)
    return false;
  char url_buf[AsyncWebServerRequest::URL_BUF_SIZE];
  StringRef url = request->url_to(url_buf);
  if (url == "/scope")
    return true;
  return url.size() > 7 && std::strncmp(url.c_str(), "/scope/", 7) == 0;
}

void LineScope::handleRequest(AsyncWebServerRequest *request) {
  char url_buf[AsyncWebServerRequest::URL_BUF_SIZE];
  StringRef url = request->url_to(url_buf);
  if (url == "/scope" || url == "/scope/") {
    this->send_page_(request);
  } else if (url == "/scope/wave") {
    this->send_wave_(request);
  } else if (url == "/scope/trend") {
    this->send_trend_(request);
  } else if (url == "/scope/metrics") {
    this->send_metrics_(request);
  } else if (url == "/scope/stream") {
    this->start_stream_(request);
  } else if (url == "/scope/capture.wav") {
    this->send_capture_(request);
  } else {
    request->send(404);
  }
}

void LineScope::send_page_(AsyncWebServerRequest *req) {
  if (this->page_ == nullptr) {
    req->send(500, "text/plain", "page not embedded");
    return;
  }
  auto *res = req->beginResponse(200, "text/html", this->page_, this->page_len_);
  res->addHeader("Content-Encoding", "gzip");
  res->addHeader("Cache-Control", "no-cache");
  req->send(res);
}

static float arg_float(AsyncWebServerRequest *req, const char *name, float def, float lo, float hi) {
  if (!req->hasArg(name))
    return def;
  std::string s = req->arg(name);
  char *end = nullptr;
  float v = std::strtof(s.c_str(), &end);
  if (end == s.c_str() || !std::isfinite(v))
    return def;
  return v < lo ? lo : (v > hi ? hi : v);
}

template<typename T> static void put(std::vector<uint8_t> &out, const T &v) {
  const auto *p = reinterpret_cast<const uint8_t *>(&v);
  out.insert(out.end(), p, p + sizeof(T));
}

// Binary layout (little endian):
//   u32 magic "LSW1" | u32 seq | u32 n | f32 dt | f32 t0 | u32 flags(bit0 triggered, bit1 synced on b) | f32 fs | u32 reserved
//   f32 a[n] | f32 b[n]
void LineScope::send_wave_(AsyncWebServerRequest *req) {
  const float cycles = arg_float(req, "cycles", 2.0f, 0.25f, 64.0f);
  const size_t points = (size_t) arg_float(req, "points", 1500.0f, 16.0f, 4096.0f);
  Wave w;
  w.a.reserve(points);
  w.b.reserve(points);
  float fs;
  {
    std::lock_guard<std::mutex> guard(this->lock_);
    this->dsp_.snapshot(cycles, points, w);
    fs = this->dsp_.get_sample_rate();
  }
  const uint32_t n = w.a.size();
  std::vector<uint8_t> out;
  out.reserve(32 + 8 * n);
  put<uint32_t>(out, 0x3157534C);  // "LSW1"
  put<uint32_t>(out, w.seq);
  put<uint32_t>(out, n);
  put<float>(out, w.dt);
  put<float>(out, w.t0);
  put<uint32_t>(out, (w.triggered ? 1u : 0u) | (w.sync_b ? 2u : 0u));
  put<float>(out, fs);
  put<uint32_t>(out, 0);
  const auto *pa = reinterpret_cast<const uint8_t *>(w.a.data());
  const auto *pb = reinterpret_cast<const uint8_t *>(w.b.data());
  out.insert(out.end(), pa, pa + n * sizeof(float));
  out.insert(out.end(), pb, pb + n * sizeof(float));
  auto *res = req->beginResponse(200, "application/octet-stream", out.data(), out.size());
  res->addHeader("Cache-Control", "no-store");
  req->send(res);  // sends synchronously, `out` stays alive until here
}

// Binary layout: u32 magic "LST1" | u32 n | f32 rms_a[n] | f32 rms_b[n] | f32 freq[n]   (oldest first, per cycle)
void LineScope::send_trend_(AsyncWebServerRequest *req) {
  Trend t;
  {
    std::lock_guard<std::mutex> guard(this->lock_);
    this->dsp_.trend(t);
  }
  const uint32_t n = t.rms_a.size();
  std::vector<uint8_t> out;
  out.reserve(8 + 12 * n);
  put<uint32_t>(out, 0x3154534C);  // "LST1"
  put<uint32_t>(out, n);
  for (const auto *vec : {&t.rms_a, &t.rms_b, &t.freq}) {
    const auto *p = reinterpret_cast<const uint8_t *>(vec->data());
    out.insert(out.end(), p, p + n * sizeof(float));
  }
  auto *res = req->beginResponse(200, "application/octet-stream", out.data(), out.size());
  res->addHeader("Cache-Control", "no-store");
  req->send(res);
}

static void json_num(std::string &o, float v, int decimals = 4) {
  if (!std::isfinite(v)) {
    o += "null";
    return;
  }
  char b[32];
  snprintf(b, sizeof(b), "%.*f", decimals, v);
  o += b;
}

static void json_leg(std::string &o, const char *key, const LegStats &l, int nh) {
  o += "\"";
  o += key;
  o += "\":{\"rms\":";
  json_num(o, l.rms);
  o += ",\"pk_pos\":";
  json_num(o, l.peak_pos, 3);
  o += ",\"pk_neg\":";
  json_num(o, l.peak_neg, 3);
  o += ",\"vpp\":";
  json_num(o, l.vpp, 3);
  o += ",\"crest\":";
  json_num(o, l.crest);
  o += ",\"cyc_min\":";
  json_num(o, l.rms_cycle_min);
  o += ",\"cyc_max\":";
  json_num(o, l.rms_cycle_max);
  o += ",\"fund\":";
  json_num(o, l.fundamental);
  o += ",\"thd\":";
  json_num(o, l.thd);
  o += ",\"h\":[";
  for (int h = 0; h < nh; h++) {
    if (h)
      o += ",";
    json_num(o, l.harmonics[h], 3);
  }
  o += "]}";
}

void LineScope::metrics_json_(std::string &o, const Results &r, float fs) const {
  char b[96];
  o.reserve(1800);
  o += "{\"name\":\"";
  o += App.get_friendly_name().empty() ? App.get_name() : App.get_friendly_name();
  snprintf(b, sizeof(b), "\",\"seq\":%u,\"uptime_ms\":%u,\"fs\":", (unsigned) r.seq, (unsigned) millis());
  o += b;
  json_num(o, fs, 3);
  snprintf(b, sizeof(b), ",\"locked\":%s,\"sync\":\"%s\",\"cycles\":%u,\"freq\":", r.locked ? "true" : "false",
           r.sync_b ? "L2" : "L1", (unsigned) r.cycles);
  o += b;
  json_num(o, r.frequency, 5);
  o += ",\"freq_min\":";
  json_num(o, r.freq_cycle_min, 4);
  o += ",\"freq_max\":";
  json_num(o, r.freq_cycle_max, 4);
  o += ",\"phase\":";
  json_num(o, r.phase_ab, 3);
  o += ",\"gain_a\":";
  json_num(o, this->gain_a_, 4);
  o += ",\"gain_b\":";
  json_num(o, this->gain_b_, 4);
  o += ",\"ppm\":";
  json_num(o, this->clock_ppm_, 3);
  snprintf(b, sizeof(b), ",\"invert_b\":%s,\"overruns\":%u,\"read_errors\":%u,", this->invert_b_ ? "true" : "false",
           (unsigned) this->overruns_.load(), (unsigned) this->read_errors_.load());
  o += b;
  json_leg(o, "a", r.a, this->harmonics_);
  o += ",";
  json_leg(o, "b", r.b, this->harmonics_);
  o += ",";
  json_leg(o, "ab", r.ab, this->harmonics_);
  o += "}";
}

void LineScope::send_metrics_(AsyncWebServerRequest *req) {
  Results r;
  float fs;
  {
    std::lock_guard<std::mutex> guard(this->lock_);
    r = this->latest_;
    fs = this->dsp_.get_sample_rate();
  }
  std::string json;
  this->metrics_json_(json, r, fs);
  auto *res = req->beginResponse(200, "application/json", json);
  res->addHeader("Cache-Control", "no-store");
  req->send(res);
}

// ---------------------------------------------------------------------------
// live stream: GET /scope/stream?rate=<Hz>
//
// One long-lived chunked HTTP response per client (the same trick ESPHome's /events uses), so it rides on the
// normal web server port and works through anything that passes plain HTTP. The body is a sequence of
// messages, each `u32 magic | u32 payload_len | payload` (little endian):
//   LSH1  f32 fs | u32 decim | f32 rate | u32 trend_size     once, at the start
//   LSS1  u32 flags(bit0 gap) | f32 rate | f32 volts_per_lsb | u32 n | i16 [a,b] * n
//   LST2  u32 n | f32 [rms_a, rms_b, freq] * n                 new per-cycle trend entries
//   LSM1  metrics JSON (same as /scope/metrics)                once per report interval
// Sessions are serviced from loop() with non-blocking sends; a slow client just falls behind and gets a gap.
// ---------------------------------------------------------------------------

namespace {

int nonblocking_send(httpd_handle_t hd, int sockfd, const char *buf, size_t buf_len, int flags) {
  if (buf == nullptr)
    return HTTPD_SOCK_ERR_INVALID;
  int ret = send(sockfd, buf, buf_len, flags | MSG_DONTWAIT);
  if (ret < 0) {
    if (errno == EAGAIN || errno == EWOULDBLOCK)
      return HTTPD_SOCK_ERR_TIMEOUT;
    return HTTPD_SOCK_ERR_FAIL;
  }
  return ret;
}

template<typename T> void put_at(std::vector<uint8_t> &out, size_t pos, const T &v) {
  std::memcpy(out.data() + pos, &v, sizeof(T));
}

// Reserve a message header, returns its offset; finish with end_msg().
size_t begin_msg(std::vector<uint8_t> &out, uint32_t magic) {
  const size_t at = out.size();
  put<uint32_t>(out, magic);
  put<uint32_t>(out, 0);
  return at;
}
void end_msg(std::vector<uint8_t> &out, size_t at) {
  put_at<uint32_t>(out, at + 4, (uint32_t) (out.size() - at - 8));
}

constexpr size_t CHUNK_HEAD = 10;  // "XXXXXXXX\r\n"

}  // namespace

void LineScope::start_stream_(AsyncWebServerRequest *request) {
  // httpd task
  size_t open = 0;
  {
    std::lock_guard<std::mutex> guard(this->streams_lock_);
    for (auto *ses : this->streams_)
      if (!ses->dead.load() && !ses->closing)
        open++;
  }
  if (open >= MAX_STREAMS) {
    request->send(503, "text/plain", "too many streams");
    return;
  }

  const float want = arg_float(request, "rate", 24000.0f, 1000.0f, 96000.0f);
  auto *ses = new StreamSession();  // NOLINT(cppcoreguidelines-owning-memory)
  ses->decim = (uint32_t) std::lround((float) this->sample_rate_ / want);
  if (ses->decim < 1)
    ses->decim = 1;
  if (ses->decim > 64)
    ses->decim = 64;
  float fs;
  {
    std::lock_guard<std::mutex> guard(this->lock_);
    fs = this->dsp_.get_sample_rate();
    // Start half a ring back so the page can trigger and draw right away.
    const uint64_t n = this->dsp_.samples_total();
    const uint64_t pre = this->ring_size_ / 2;
    ses->cursor = n > pre ? n - pre : 0;
  }

  std::vector<uint8_t> hello;
  const size_t at = begin_msg(hello, MSG_HELLO);
  put<float>(hello, fs);
  put<uint32_t>(hello, ses->decim);
  put<float>(hello, fs / (float) ses->decim);
  put<uint32_t>(hello, this->trend_size_);
  end_msg(hello, at);

  httpd_req_t *req = *request;
  httpd_resp_set_status(req, HTTPD_200);
  httpd_resp_set_type(req, "application/octet-stream");
  httpd_resp_set_hdr(req, "Cache-Control", "no-store");
  httpd_resp_set_hdr(req, "X-Accel-Buffering", "no");
  if (httpd_resp_send_chunk(req, reinterpret_cast<const char *>(hello.data()), hello.size()) != ESP_OK) {
    delete ses;  // NOLINT(cppcoreguidelines-owning-memory)
    return;
  }
  ses->hd = req->handle;
  ses->fd = httpd_req_to_sockfd(req);
  req->sess_ctx = ses;
  req->free_ctx = LineScope::stream_closed_;
  httpd_sess_set_send_override(ses->hd, ses->fd, nonblocking_send);
  ESP_LOGD(TAG, "Stream opened (fd %d, decim %u)", ses->fd, (unsigned) ses->decim);

  std::lock_guard<std::mutex> guard(this->streams_lock_);
  this->streams_.push_back(ses);
}

void LineScope::stream_closed_(void *ctx) {
  // httpd task, when the socket goes away. The main loop frees the session.
  auto *ses = static_cast<StreamSession *>(ctx);
  ESP_LOGD(TAG, "Stream closed (fd %d)", ses->fd);
  ses->dead.store(true);
}

void LineScope::service_streams_() {
  std::lock_guard<std::mutex> guard(this->streams_lock_);
  for (size_t i = 0; i < this->streams_.size();) {
    auto *ses = this->streams_[i];
    if (ses->dead.load()) {
      delete ses;  // NOLINT(cppcoreguidelines-owning-memory)
      this->streams_[i] = this->streams_.back();
      this->streams_.pop_back();
      continue;
    }
    if (!ses->closing && this->flush_stream_(ses)) {
      this->fill_stream_(ses);
      this->flush_stream_(ses);
    }
    i++;
  }
}

// Push out whatever is pending. True when the buffer is empty and a new chunk can be built.
bool LineScope::flush_stream_(StreamSession *ses) {
  while (ses->sent < ses->buf.size()) {
    const int n = httpd_socket_send(ses->hd, ses->fd, reinterpret_cast<const char *>(ses->buf.data()) + ses->sent,
                                    ses->buf.size() - ses->sent, 0);
    if (n == HTTPD_SOCK_ERR_TIMEOUT || n == 0)
      break;  // socket buffer full, retry next loop
    if (n < 0) {
      ESP_LOGD(TAG, "Stream send failed (fd %d)", ses->fd);
      ses->closing = true;
      httpd_sess_trigger_close(ses->hd, ses->fd);
      return false;
    }
    ses->sent += n;
    ses->stall_since = 0;
  }
  if (ses->sent < ses->buf.size()) {
    const uint32_t now = millis();
    if (ses->stall_since == 0) {
      ses->stall_since = now | 1;
    } else if (now - ses->stall_since > STREAM_STALL_MS) {
      ESP_LOGW(TAG, "Closing stuck stream (fd %d)", ses->fd);
      ses->closing = true;
      httpd_sess_trigger_close(ses->hd, ses->fd);
    }
    return false;
  }
  ses->buf.clear();
  ses->sent = 0;
  return true;
}

void LineScope::fill_stream_(StreamSession *ses) {
  auto &out = ses->buf;
  out.resize(CHUNK_HEAD);

  Results r;
  bool new_metrics = false;
  float fs;
  {
    std::lock_guard<std::mutex> guard(this->lock_);
    fs = this->dsp_.get_sample_rate();
    const float rate = fs / (float) ses->decim;
    const float scale = std::max(std::fabs(this->gain_a_), std::fabs(this->gain_b_)) / 32000.0f;

    // samples (message payloads aren't aligned, so go through aligned scratch)
    this->stream_samples_.resize(STREAM_MAX_POINTS * 2);
    bool gap = false;
    const size_t n = this->dsp_.read_stream(ses->cursor, ses->decim, scale, this->stream_samples_.data(),
                                            STREAM_MAX_POINTS, gap);
    if (n > 0) {
      const size_t at = begin_msg(out, MSG_SAMPLES);
      put<uint32_t>(out, gap ? 1u : 0u);
      put<float>(out, rate);
      put<float>(out, scale);
      put<uint32_t>(out, (uint32_t) n);
      const auto *p = reinterpret_cast<const uint8_t *>(this->stream_samples_.data());
      out.insert(out.end(), p, p + n * 2 * sizeof(int16_t));
      end_msg(out, at);
    }

    // trend
    this->stream_trend_.resize(STREAM_MAX_TREND * 3);
    const size_t tn = this->dsp_.read_trend(ses->trend_cursor, this->stream_trend_.data(), STREAM_MAX_TREND);
    if (tn > 0) {
      const size_t at = begin_msg(out, MSG_TREND);
      put<uint32_t>(out, (uint32_t) tn);
      const auto *p = reinterpret_cast<const uint8_t *>(this->stream_trend_.data());
      out.insert(out.end(), p, p + tn * 3 * sizeof(float));
      end_msg(out, at);
    }

    if (this->latest_.seq != ses->metrics_seq) {
      r = this->latest_;
      ses->metrics_seq = r.seq;
      new_metrics = true;
    }
  }

  if (new_metrics) {
    std::string json;
    this->metrics_json_(json, r, fs);
    const size_t at = begin_msg(out, MSG_METRICS);
    out.insert(out.end(), json.begin(), json.end());
    end_msg(out, at);
  }

  if (out.size() == CHUNK_HEAD) {
    out.clear();
    return;
  }
  // wrap as one HTTP chunk
  char head[CHUNK_HEAD + 1];
  snprintf(head, sizeof(head), "%08X\r\n", (unsigned) (out.size() - CHUNK_HEAD));
  std::memcpy(out.data(), head, CHUNK_HEAD);
  out.push_back('\r');
  out.push_back('\n');
  ses->sent = 0;
}

// ---------------------------------------------------------------------------
// capture: snapshot a window of raw samples around "now" and serve it as a WAV file
// ---------------------------------------------------------------------------

bool LineScope::request_capture(float before_s, float after_s, const std::string &reason) {
  if (this->hist_ == nullptr) {
    ESP_LOGW(TAG, "Capture requested, but there is no capture buffer");
    return false;
  }
  if (this->cap_pending_) {
    ESP_LOGW(TAG, "Capture requested while another one is still recording, ignored");
    return false;
  }
  if (!std::isfinite(before_s) || before_s < 0)
    before_s = 0;
  if (!std::isfinite(after_s) || after_s < 0)
    after_s = 0;
  if (before_s > this->capture_s_)
    before_s = this->capture_s_;
  if (after_s > this->capture_s_ - before_s)
    after_s = this->capture_s_ - before_s;
  const float fs = (float) this->sample_rate_;
  const uint64_t now = this->hist_total_.load(std::memory_order_acquire);
  uint64_t pre = (uint64_t) std::lround(before_s * fs);
  if (pre > now)
    pre = now;  // not that much history since boot
  const uint64_t post = (uint64_t) std::lround(after_s * fs);
  if (pre + post == 0) {
    ESP_LOGW(TAG, "Capture requested with zero length, ignored");
    return false;
  }
  this->cap_trigger_ = now;
  this->cap_start_ = now - pre;
  this->cap_end_ = now + post;
  this->cap_pending_ = true;
  this->cap_reason_ = reason.substr(0, MAX_REASON);
  ESP_LOGI(TAG, "Capture %u: %.2f s before + %.2f s after%s%s", (unsigned) this->cap_next_id_, (float) pre / fs,
           (float) post / fs, reason.empty() ? "" : ", reason: ", this->cap_reason_.c_str());
  return true;
}

namespace {

void put_info(std::vector<uint8_t> &out, const char *key, const std::string &value) {
  out.insert(out.end(), key, key + 4);
  const uint32_t len = value.size() + 1;
  put<uint32_t>(out, len);
  out.insert(out.end(), value.begin(), value.end());
  out.push_back(0);
  if (len & 1)
    out.push_back(0);
}

}  // namespace

void LineScope::service_capture_() {
  if (!this->cap_pending_)
    return;
  const uint64_t total = this->hist_total_.load(std::memory_order_acquire);
  if (total < this->cap_end_)
    return;
  const uint64_t guard_frames = (uint64_t) (HIST_GUARD_S * (float) this->sample_rate_);
  auto still_there = [&](uint64_t head) { return this->cap_start_ + this->hist_frames_ >= head + guard_frames; };
  const uint32_t id = this->cap_next_id_;
  if (!still_there(total)) {
    // Only happens if a download held the buffer for longer than HIST_SLACK_S.
    ESP_LOGW(TAG, "Capture %u dropped: samples were overwritten before it could be saved", (unsigned) id);
    this->cap_pending_ = false;
    this->cap_next_id_++;
    return;
  }
  std::unique_lock<std::mutex> guard(this->capture_lock_, std::try_to_lock);
  if (!guard.owns_lock())
    return;  // previous capture is being downloaded, retry next loop

  const uint32_t frames = this->cap_end_ - this->cap_start_;
  const float fs = (float) this->sample_rate_;
  const float duration = (float) frames / fs;
  const float offset = (float) (this->cap_trigger_ - this->cap_start_) / fs;

  // Copy out of the ring (at most two pieces around the wrap). The capture task keeps writing ahead of us;
  // still_there() above leaves it HIST_SLACK_S - HIST_GUARD_S of room.
  uint8_t *data = this->cap_buf_ + WAV_HEAD_MAX;
  const size_t from = this->cap_start_ % this->hist_frames_;
  const size_t first = std::min<size_t>(frames, this->hist_frames_ - from);
  std::memcpy(data, this->hist_ + from * FRAME_BYTES, first * FRAME_BYTES);
  std::memcpy(data + first * FRAME_BYTES, this->hist_, (frames - first) * FRAME_BYTES);
  if (!still_there(this->hist_total_.load(std::memory_order_acquire))) {
    ESP_LOGW(TAG, "Capture %u dropped: copy was too slow", (unsigned) id);
    this->cap_len_ = 0;
    this->cap_pending_ = false;
    this->cap_next_id_++;
    return;
  }

  // WAV header: fmt, LIST/INFO with name and calibration (ffmpeg carries those over as tags), data
  const uint32_t data_len = frames * FRAME_BYTES;
  const StringRef &name = App.get_friendly_name().empty() ? App.get_name() : App.get_friendly_name();
  char buf[256];
  std::vector<uint8_t> info;
  info.insert(info.end(), {'I', 'N', 'F', 'O'});
  if (this->cap_reason_.empty()) {
    snprintf(buf, sizeof(buf), "%s capture %u", name.c_str(), (unsigned) id);
  } else {
    snprintf(buf, sizeof(buf), "%s capture %u (%s)", name.c_str(), (unsigned) id, this->cap_reason_.c_str());
  }
  put_info(info, "INAM", buf);
  snprintf(buf, sizeof(buf),
           "Raw ADC, full scale = gain volts. L1 (left) gain %.4f V, L2 (right) gain %.4f V, L2 %s. "
           "Clock correction %.3f ppm. Trigger at %.3f s.",
           this->gain_a_, this->gain_b_, this->invert_b_ ? "needs inverting" : "not inverted", this->clock_ppm_,
           offset);
  put_info(info, "ICMT", buf);
  put_info(info, "ISFT", "ESPHome linescope");

  std::vector<uint8_t> head;
  head.insert(head.end(), {'R', 'I', 'F', 'F'});
  put<uint32_t>(head, 0);  // patched below
  head.insert(head.end(), {'W', 'A', 'V', 'E', 'f', 'm', 't', ' '});
  put<uint32_t>(head, 16);
  put<uint16_t>(head, 1);  // PCM
  put<uint16_t>(head, 2);
  put<uint32_t>(head, this->sample_rate_);
  put<uint32_t>(head, this->sample_rate_ * FRAME_BYTES);
  put<uint16_t>(head, FRAME_BYTES);
  put<uint16_t>(head, 24);
  head.insert(head.end(), {'L', 'I', 'S', 'T'});
  put<uint32_t>(head, info.size());
  head.insert(head.end(), info.begin(), info.end());
  head.insert(head.end(), {'d', 'a', 't', 'a'});
  put<uint32_t>(head, data_len);
  put_at<uint32_t>(head, 4, (uint32_t) (head.size() - 8 + data_len));
  if (head.size() > WAV_HEAD_MAX) {
    ESP_LOGE(TAG, "WAV header too large (%u bytes)", (unsigned) head.size());
    this->cap_len_ = 0;
    this->cap_pending_ = false;
    this->cap_next_id_++;
    return;
  }
  this->cap_off_ = WAV_HEAD_MAX - head.size();
  std::memcpy(this->cap_buf_ + this->cap_off_, head.data(), head.size());
  this->cap_len_ = head.size() + data_len;
  this->cap_id_ = id;
  this->cap_pending_ = false;
  this->cap_next_id_++;
  guard.unlock();

  std::string url;
  for (const auto &ip : network::get_ip_addresses()) {
    if (ip.is_set() && ip.is_ip4()) {
      char ipbuf[network::IP_ADDRESS_BUFFER_SIZE];
      snprintf(buf, sizeof(buf), "http://%s:%u/scope/capture.wav?id=%u", ip.str_to(ipbuf),
               (unsigned) this->base_->get_port(), (unsigned) id);
      url = buf;
      break;
    }
  }
  ESP_LOGI(TAG, "Capture %u ready: %.2f s, %u bytes", (unsigned) id, duration, (unsigned) this->cap_len_);
  this->capture_callback_.call(id, duration, offset, url, this->cap_reason_);
}

// GET /scope/capture.wav[?id=N]  latest finished capture; with id, 404 unless it's still that one
void LineScope::send_capture_(AsyncWebServerRequest *request) {
  std::lock_guard<std::mutex> guard(this->capture_lock_);
  if (this->cap_len_ == 0) {
    request->send(404, "text/plain", "no capture");
    return;
  }
  if (request->hasArg("id") && std::strtoul(request->arg("id").c_str(), nullptr, 10) != this->cap_id_) {
    request->send(404, "text/plain", "capture was replaced");
    return;
  }
  char disposition[64];
  snprintf(disposition, sizeof(disposition), "attachment; filename=\"linescope-%u.wav\"", (unsigned) this->cap_id_);
  httpd_req_t *req = *request;
  httpd_resp_set_status(req, HTTPD_200);
  httpd_resp_set_type(req, "audio/wav");
  httpd_resp_set_hdr(req, "Cache-Control", "no-store");
  httpd_resp_set_hdr(req, "Content-Disposition", disposition);
  // Blocks this httpd task for the whole transfer (a few MB); the main loop just waits for the lock.
  httpd_resp_send(req, reinterpret_cast<const char *>(this->cap_buf_ + this->cap_off_), this->cap_len_);
}

}  // namespace linescope
}  // namespace esphome
