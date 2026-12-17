#pragma once

#include <string>

#include "esphome/core/component.h"
#include "esphome/core/hal.h"
#include "esphome/core/helpers.h"
#include "esphome/core/preferences.h"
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
  // After the UART (BUS) and the preferences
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

  // True while the UART belongs to the bootloader: anything else written to
  // it then is only noise to the bootloader (it skips it), but gets nowhere
  bool is_flashing() const { return this->phase_ >= Phase::RETRY; }

 protected:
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
  void publish_versions_();

  void start_flash_(bool bootloader_waiting);
  void begin_attempt_(bool bootloader_waiting);
  void fail_attempt_(const char *reason);
  void finish_flash_();
  void set_pending_(bool pending);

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

  // "<length> <crc32>", as the AVR's firmware reports it
  std::string expected_;
  // What the AVR reported last ("" before it did, or if it didn't answer)
  std::string installed_;
  bool queried_{false};
  uint8_t query_tries_{0};
  // An auto update is tried once per boot (and on the power-on after a failed one)
  bool auto_tried_{false};

  // A flash didn't start or broke off: retried while the bootloader waits
  // after the next power-on (kept in flash so it survives that)
  bool pending_{false};
  ESPPreferenceObject pending_pref_;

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

}  // namespace esphome::stk500v2
