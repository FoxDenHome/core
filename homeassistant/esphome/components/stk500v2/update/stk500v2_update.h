#pragma once

#include <string>

#include "esphome/core/automation.h"
#include "esphome/core/component.h"
#include "esphome/core/hal.h"
#include "esphome/core/helpers.h"
#include "esphome/components/uart/uart.h"
#include "esphome/components/update/update_entity.h"

namespace esphome::stk500v2 {

// Flashes the image built into this firmware into an AVR through its stk500v2
// bootloader (Atmel AVR068, as the Arduino Mega 2560's bootloader speaks it),
// and tells HA whether the AVR runs that image. See __init__.py.
class Stk500v2Update : public update::UpdateEntity, public Component, public uart::UARTDevice {
 public:
  void setup() override;
  void loop() override;
  void dump_config() override;
  // After the UART (BUS)
  float get_setup_priority() const override { return setup_priority::DATA; }

  void perform(bool force) override;
  void check() override;

  void set_image(const uint8_t *data, size_t size, uint32_t crc) {
    this->image_ = data;
    this->image_size_ = size;
    this->image_crc_ = crc;
  }
  void set_version_command(const char *command) { this->version_command_ = command; }
  void set_version_reply(const char *reply) { this->version_reply_ = reply; }
  void set_bootloader_command(const char *command) { this->bootloader_command_ = command; }
  void set_reset_pin(GPIOPin *pin) { this->reset_pin_ = pin; }
  void set_signature(uint32_t signature) { this->signature_ = signature; }
  void set_page_size(uint16_t page_size) { this->page_size_ = page_size; }
  void set_auto_update(bool auto_update) { this->auto_update_ = auto_update; }
  void set_ready_line(const char *line) { this->ready_line_ = line; }
  void add_on_ready_callback(std::function<void()> &&callback) { this->ready_callback_.add(std::move(callback)); }

  // True while the UART belongs to the bootloader. Don't write anything else
  // to it then: bytes landing inside a frame break it, and a page write cut
  // off halfway leaves the AVR with half an application
  bool is_flashing() const { return this->phase_ >= Phase::RETRY; }
  // Restarts the AVR's application: into its bootloader (reset_pin or
  // bootloader_command) and straight out again
  void restart_avr();

 protected:
  // Logged by number when an attempt fails: keep the order
  enum class Phase : uint8_t {
    IDLE,
    QUERY,  // version_command sent, waiting for its reply line
    // Bootloader phases from here on (see is_flashing())
    RETRY,  // between attempts
    ENTER,  // reset pulse or bootloader_command given, waiting for the bootloader
    SYNC,   // CMD_SIGN_ON until it answers
    SIGNATURE,
    PROGMODE,
    ERASE,
    WRITE_ADDRESS,
    WRITE,
    VERIFY_ADDRESS,
    VERIFY,
    LEAVE,
  };

  void read_line_byte_(uint8_t c);
  void handle_line_();
  void query_timeout_();
  void avr_started_();
  void leave_bootloader_();
  void publish_versions_();

  void start_flash_();
  void begin_attempt_();
  void fail_attempt_(const char *reason, bool final = false);
  void finish_flash_();

  void read_frame_byte_(uint8_t c);
  void handle_reply_(const uint8_t *body, size_t len);
  void send_(const uint8_t *body, size_t len);
  void send_load_address_(uint32_t byte_address);
  void send_write_();
  void send_read_();
  void set_progress_();

  const uint8_t *image_{nullptr};
  size_t image_size_{0};
  uint32_t image_crc_{0};
  const char *version_command_{nullptr};
  const char *version_reply_{nullptr};
  const char *bootloader_command_{nullptr};
  GPIOPin *reset_pin_{nullptr};
  uint32_t signature_{0};
  uint16_t page_size_{256};
  bool auto_update_{true};
  const char *ready_line_{nullptr};
  CallbackManager<void()> ready_callback_;
  // on_ready ran for the firmware the AVR runs now
  bool ready_{false};

  // "<length> <crc32>", as the AVR's firmware reports it
  std::string expected_;
  // What the AVR reported last ("" before it did, or if it didn't answer)
  std::string installed_;
  bool queried_{false};
  uint8_t query_tries_{0};
  // An auto update is tried once per boot, and only for a firmware the AVR reported
  bool auto_tried_{false};

  // The last flash failed (until the next one, or the AVR reports this image)
  bool failed_{false};

  Phase phase_{Phase::IDLE};
  uint32_t phase_start_{0};
  uint8_t attempt_{0};

  // App mode: the line being received
  std::string line_;

  // Bootloader mode: one request in flight, and the reply being parsed
  uint8_t seq_{0};
  bool waiting_{false};
  uint32_t sent_at_{0};
  uint8_t rx_state_{0};
  uint8_t rx_seq_{0};
  uint16_t rx_len_{0};
  uint16_t rx_pos_{0};
  uint8_t rx_checksum_{0};
  uint8_t rx_body_[300];
  uint8_t tx_[300];

  uint32_t offset_{0};
  uint32_t read_signature_{0};
  uint8_t signature_index_{0};
  uint8_t last_progress_{0xFF};

  HighFrequencyLoopRequester high_freq_;
};

class ReadyTrigger : public Trigger<> {
 public:
  explicit ReadyTrigger(Stk500v2Update *parent) {
    parent->add_on_ready_callback([this]() { this->trigger(); });
  }
};

}  // namespace esphome::stk500v2
