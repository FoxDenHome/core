#include "stk500v2_update.h"

#include <cinttypes>
#include <cstring>

#include "esphome/core/application.h"
#ifdef USE_CONTROLLER_REGISTRY
#include "esphome/core/controller_registry.h"
#endif
#include "esphome/core/log.h"

namespace esphome::stk500v2 {

static const char *const TAG = "stk500v2";

// Atmel AVR068 (STK500 communication protocol, version 2)
static const uint8_t MESSAGE_START = 0x1B;
static const uint8_t TOKEN = 0x0E;
static const uint8_t CMD_SIGN_ON = 0x01;
static const uint8_t CMD_LOAD_ADDRESS = 0x06;
static const uint8_t CMD_ENTER_PROGMODE_ISP = 0x10;
static const uint8_t CMD_LEAVE_PROGMODE_ISP = 0x11;
static const uint8_t CMD_CHIP_ERASE_ISP = 0x12;
static const uint8_t CMD_PROGRAM_FLASH_ISP = 0x13;
static const uint8_t CMD_READ_FLASH_ISP = 0x14;
static const uint8_t CMD_READ_SIGNATURE_ISP = 0x1B;
static const uint8_t STATUS_CMD_OK = 0x00;

// How long the AVR gets to answer version_command (it may still be booting,
// or sitting in its bootloader after a power-on), and how often it is asked
static const uint32_t QUERY_TIMEOUT_MS = 2000;
static const uint8_t QUERY_TRIES = 3;
static const uint32_t QUERY_RETRY_MS = 5000;
// The first check after boot: an AVR powered on together with us sits in
// its bootloader for a while first (seconds, if it saw our boot ROM's output)
static const uint32_t FIRST_CHECK_MS = 10000;
// After a flash, until its new firmware answers
static const uint32_t RECHECK_MS = 3000;
// After QUERY_TRIES without an answer: unknown, so nothing is flashed, and
// asked again this much later
static const uint32_t UNKNOWN_RETRY_MS = 30000;

static const uint32_t RESET_PULSE_MS = 10;
// After the reset pulse or bootloader_command, before talking to the bootloader
static const uint32_t ENTER_WAIT_MS = 50;
static const uint32_t SYNC_INTERVAL_MS = 100;
static const uint32_t SYNC_TIMEOUT_MS = 3000;
// A page write takes ~5 ms, a page read ~25 ms at 115200 baud
static const uint32_t REPLY_TIMEOUT_MS = 1000;
static const uint8_t MAX_ATTEMPTS = 5;
// Between attempts. Short: the bootloader leaves for the application after a
// few seconds without a message, and an interrupted flash has none to run.
static const uint32_t RETRY_WAIT_MS = 200;

static const size_t MAX_LINE = 128;

void Stk500v2Update::setup() {
  if (this->reset_pin_ != nullptr) {
    this->reset_pin_->setup();
    this->reset_pin_->digital_write(true);
  }

  char expected[24];
  snprintf(expected, sizeof(expected), "%u %08" PRIx32, (unsigned) this->image_size_, this->image_crc_);
  this->expected_ = expected;
  char crc[9];
  snprintf(crc, sizeof(crc), "%08" PRIx32, this->image_crc_);
  this->update_info_.latest_version = crc;

  this->publish_versions_();
  this->set_timeout("check", FIRST_CHECK_MS, [this]() { this->check(); });
}

void Stk500v2Update::dump_config() {
  ESP_LOGCONFIG(TAG,
                "STK500v2 update:\n"
                "  Image: %u bytes, CRC-32 %08" PRIx32 "\n"
                "  Signature: 0x%06" PRIX32 "\n"
                "  Page size: %u\n"
                "  Auto update: %s",
                (unsigned) this->image_size_, this->image_crc_, this->signature_, this->page_size_,
                YESNO(this->auto_update_));
  LOG_PIN("  Reset pin: ", this->reset_pin_);
  if (this->bootloader_command_ != nullptr) {
    ESP_LOGCONFIG(TAG, "  Bootloader command: %s", this->bootloader_command_);
  }
  ESP_LOGCONFIG(TAG, "  Update: '%s'", this->get_name().c_str());
}

void Stk500v2Update::loop() {
  uint8_t c;

  // millis() only after reading: handling a reply sends the next request,
  // which sets sent_at_, and with an older now the unsigned now - sent_at_
  // wraps around and times the request out at once (a page frame keeps the
  // UART busy for milliseconds, so that hit nearly every page)
  if (!this->is_flashing()) {
    while (this->available() && this->read_byte(&c)) {
      this->read_line_byte_(c);
    }
    const uint32_t now = millis();
    if (this->phase_ == Phase::QUERY && now - this->phase_start_ > QUERY_TIMEOUT_MS) {
      this->query_timeout_();
    }
    return;
  }

  while (this->available() && this->read_byte(&c)) {
    this->read_frame_byte_(c);
    if (!this->is_flashing()) {
      return;
    }
  }
  const uint32_t now = millis();

  switch (this->phase_) {
    case Phase::ENTER:
      if (now - this->phase_start_ >= ENTER_WAIT_MS) {
        // Whatever the application answered to bootloader_command
        while (this->available() && this->read_byte(&c)) {
        }
        this->phase_ = Phase::SYNC;
        this->phase_start_ = now;
        this->waiting_ = false;
      }
      break;
    case Phase::SYNC:
      if (now - this->phase_start_ > SYNC_TIMEOUT_MS) {
        this->fail_attempt_("the bootloader didn't answer");
      } else if (!this->waiting_ || now - this->sent_at_ >= SYNC_INTERVAL_MS) {
        // Always as sequence 1: the Mega's bootloader takes only 1 or the
        // number after its last reply, so a repeat with 2, 3, ... after a
        // sign-on it missed while starting would be ignored
        this->seq_ = 0;
        const uint8_t sign_on[] = {CMD_SIGN_ON};
        this->send_(sign_on, sizeof(sign_on));
      }
      break;
    case Phase::RETRY:
      break;
    default:
      if (this->waiting_ && now - this->sent_at_ > REPLY_TIMEOUT_MS) {
        this->fail_attempt_("the bootloader stopped answering");
      }
      break;
  }
}

void Stk500v2Update::check() {
  if (this->phase_ != Phase::IDLE) {
    ESP_LOGD(TAG, "Busy, not checking");
    return;
  }
  this->query_tries_++;
  this->phase_ = Phase::QUERY;
  this->phase_start_ = millis();
  ESP_LOGD(TAG, "Asking the AVR for its firmware (%u)", this->query_tries_);
  this->write_str(this->version_command_);
  this->write_byte('\n');
}

void Stk500v2Update::read_line_byte_(uint8_t c) {
  if (c == '\n') {
    this->handle_line_();
    this->line_.clear();
  } else if (c != '\r' && this->line_.size() < MAX_LINE) {
    this->line_.push_back(static_cast<char>(c));
  }
}

void Stk500v2Update::handle_line_() {
  ESP_LOGD(TAG, "<< %s", this->line_.c_str());
  // Its end: after a flash, bytes from before it may lead the line
  if (this->ready_line_ != nullptr && str_endswith(this->line_, this->ready_line_)) {
    this->avr_started_();
    return;
  }
  if (this->phase_ != Phase::QUERY) {
    return;
  }
  // Anywhere in the line: the bootloader's answer to leave_bootloader_() may
  // lead it
  const size_t at = this->line_.find(this->version_reply_);
  if (at == std::string::npos) {
    return;
  }
  this->installed_ = this->line_.substr(at + strlen(this->version_reply_));
  this->queried_ = true;
  this->query_tries_ = 0;
  this->phase_ = Phase::IDLE;
  ESP_LOGI(TAG, "The AVR runs %s, the image here is %s", this->installed_.c_str(), this->expected_.c_str());
  this->publish_versions_();
  if (this->state_ == update::UPDATE_STATE_AVAILABLE && this->auto_update_ && !this->auto_tried_) {
    this->auto_tried_ = true;
    // on_ready comes once the new firmware answers
    this->perform(false);
    return;
  }
  if (!this->ready_) {
    this->ready_ = true;
    this->ready_callback_.call();
  }
}

void Stk500v2Update::avr_started_() {
  ESP_LOGI(TAG, "The AVR started");
  this->ready_ = false;
  if (this->phase_ != Phase::IDLE) {
    // A query that's out gets its answer all the same; a flash restarts it
    return;
  }
  this->cancel_timeout("check");
  this->query_tries_ = 0;
  this->check();
}

void Stk500v2Update::leave_bootloader_() {
  // seq 1, which this bootloader takes without a sign-on. The application
  // ignores the frame: it only reads lines that start with ^
  static const uint8_t leave[] = {CMD_LEAVE_PROGMODE_ISP, 1, 1};
  this->seq_ = 0;
  this->send_(leave, sizeof(leave));
  this->waiting_ = false;
}

void Stk500v2Update::restart_avr() {
  if (this->phase_ != Phase::IDLE) {
    ESP_LOGW(TAG, "Busy, not restarting the AVR");
    return;
  }
  ESP_LOGI(TAG, "Restarting the AVR");
  if (this->reset_pin_ != nullptr) {
    this->reset_pin_->digital_write(false);
    delay(RESET_PULSE_MS);
    this->reset_pin_->digital_write(true);
  } else {
    this->write_str(this->bootloader_command_);
    this->write_byte('\n');
  }
  // Out of the bootloader at once instead of after its timeout. The
  // application announces its start with ready_line
  this->set_timeout("restart", ENTER_WAIT_MS, [this]() { this->leave_bootloader_(); });
}

void Stk500v2Update::query_timeout_() {
  this->phase_ = Phase::IDLE;
  // An AVR that powered on together with us may sit in its bootloader: our
  // boot ROM's output woke it, and it waits for as long as the line isn't
  // quiet for some seconds, which our queries and the clock's writes keep it
  // from being. This starts the application (which then sends ready_line)
  this->leave_bootloader_();
  if (this->query_tries_ < QUERY_TRIES) {
    this->set_timeout("check", QUERY_RETRY_MS, [this]() { this->check(); });
    return;
  }
  // Still booting or in its bootloader, busy, or no answer at all: unknown,
  // not out of date. Flashing it now could replace a firmware that's fine
  ESP_LOGW(TAG, "The AVR didn't report its firmware, asking again in %u s", (unsigned) (UNKNOWN_RETRY_MS / 1000));
  this->query_tries_ = 0;
  this->installed_.clear();
  this->queried_ = false;
  this->ready_ = false;
  this->publish_versions_();
  this->set_timeout("check", UNKNOWN_RETRY_MS, [this]() { this->check(); });
}

void Stk500v2Update::publish_versions_() {
  if (this->queried_) {
    const size_t space = this->installed_.rfind(' ');
    this->update_info_.current_version =
        space == std::string::npos ? this->installed_ : this->installed_.substr(space + 1);
    this->state_ =
        this->installed_ == this->expected_ ? update::UPDATE_STATE_NO_UPDATE : update::UPDATE_STATE_AVAILABLE;
  } else {
    this->update_info_.current_version.clear();
    this->state_ = update::UPDATE_STATE_UNKNOWN;
  }
  this->update_info_.has_progress = false;
  this->update_info_.progress = 0;
  this->update_info_.summary =
      this->failed_ ? "Flashing failed. If the AVR's firmware is broken now, flash it over USB (or set reset_pin)" : "";
  if (this->state_ == update::UPDATE_STATE_UNKNOWN && !this->failed_) {
    // HA reads an empty current version as out of date; only an entity
    // without a state is unknown to it (missing_state)
    this->set_has_state(false);
    this->state_callback_.call();
#ifdef USE_CONTROLLER_REGISTRY
    ControllerRegistry::notify_update(this);
#endif
    return;
  }
  this->publish_state();
}

void Stk500v2Update::perform(bool force) {
  if (this->phase_ != Phase::IDLE) {
    ESP_LOGW(TAG, "Busy, not flashing");
    return;
  }
  if (!force && this->queried_ && this->installed_ == this->expected_) {
    ESP_LOGI(TAG, "The AVR already runs this image");
    return;
  }
  this->cancel_timeout("check");
  this->start_flash_();
}

void Stk500v2Update::start_flash_() {
  ESP_LOGI(TAG, "Flashing %u bytes", (unsigned) this->image_size_);
  this->ready_ = false;
  this->attempt_ = 0;
  this->state_ = update::UPDATE_STATE_INSTALLING;
  this->update_info_.has_progress = true;
  this->update_info_.progress = 0;
  this->last_progress_ = 0xFF;
  this->publish_state();
  this->high_freq_.start();
  this->begin_attempt_();
}

void Stk500v2Update::begin_attempt_() {
  this->attempt_++;
  this->waiting_ = false;
  this->rx_state_ = 0;
  this->seq_ = 0;
  this->phase_start_ = millis();

  this->phase_ = Phase::ENTER;
  if (this->reset_pin_ != nullptr) {
    this->reset_pin_->digital_write(false);
    delay(RESET_PULSE_MS);
    this->reset_pin_->digital_write(true);
  } else {
    // The application answers this by jumping into its bootloader; a
    // bootloader still waiting from the last attempt skips it
    this->write_str(this->bootloader_command_);
    this->write_byte('\n');
  }
  this->phase_start_ = millis();
}

void Stk500v2Update::fail_attempt_(const char *reason, bool final) {
  ESP_LOGW(TAG, "Attempt %u failed in phase %u at 0x%05" PRIX32 ": %s", this->attempt_, (unsigned) this->phase_,
           this->offset_, reason);
  if (this->attempt_ < MAX_ATTEMPTS && !final) {
    // Not IDLE, so check() and perform() keep out meanwhile
    this->phase_ = Phase::RETRY;
    this->waiting_ = false;
    this->set_timeout("retry", RETRY_WAIT_MS, [this]() { this->begin_attempt_(); });
    return;
  }

  ESP_LOGE(TAG, "Flashing failed: %s", reason);
  this->high_freq_.stop();
  this->phase_ = Phase::IDLE;
  // With a reset pin the next try gets in all the same. Without one, an
  // application this broke off can't jump into the bootloader any more (the
  // bootloader only waits after a power-on, too briefly to catch it)
  this->failed_ = true;
  this->queried_ = false;
  this->publish_versions_();
  this->set_timeout("check", RECHECK_MS, [this]() { this->check(); });
}

void Stk500v2Update::finish_flash_() {
  ESP_LOGI(TAG, "Flashed and verified");
  this->high_freq_.stop();
  this->phase_ = Phase::IDLE;
  this->failed_ = false;
  this->queried_ = false;
  this->update_info_.has_progress = false;
  this->publish_versions_();
  this->set_timeout("check", RECHECK_MS, [this]() { this->check(); });
}

void Stk500v2Update::read_frame_byte_(uint8_t c) {
  switch (this->rx_state_) {
    case 0:  // MESSAGE_START, skipping whatever came before
      if (c == MESSAGE_START) {
        this->rx_checksum_ = c;
        this->rx_state_ = 1;
      }
      return;
    case 1:
      this->rx_seq_ = c;
      this->rx_state_ = 2;
      break;
    case 2:
      this->rx_len_ = c << 8;
      this->rx_state_ = 3;
      break;
    case 3:
      this->rx_len_ |= c;
      this->rx_pos_ = 0;
      this->rx_state_ = (this->rx_len_ == 0 || this->rx_len_ > sizeof(this->rx_body_)) ? 0 : 4;
      break;
    case 4:
      this->rx_state_ = c == TOKEN ? 5 : 0;
      break;
    case 5:
      this->rx_body_[this->rx_pos_++] = c;
      if (this->rx_pos_ == this->rx_len_) {
        this->rx_state_ = 6;
      }
      break;
    case 6:
      this->rx_state_ = 0;
      if (c != this->rx_checksum_) {
        ESP_LOGV(TAG, "Reply with a bad checksum");
        return;
      }
      if (this->waiting_ && this->rx_seq_ == this->seq_) {
        this->waiting_ = false;
        this->handle_reply_(this->rx_body_, this->rx_len_);
      }
      return;
  }
  this->rx_checksum_ ^= c;
}

void Stk500v2Update::send_(const uint8_t *body, size_t len) {
  if (body != this->tx_ + 5) {
    memcpy(this->tx_ + 5, body, len);
  }
  this->seq_++;
  this->tx_[0] = MESSAGE_START;
  this->tx_[1] = this->seq_;
  this->tx_[2] = len >> 8;
  this->tx_[3] = len & 0xFF;
  this->tx_[4] = TOKEN;
  uint8_t checksum = 0;
  for (size_t i = 0; i < len + 5; i++) {
    checksum ^= this->tx_[i];
  }
  this->tx_[len + 5] = checksum;
  this->write_array(this->tx_, len + 6);
  this->waiting_ = true;
  this->sent_at_ = millis();
}

void Stk500v2Update::send_load_address_(uint32_t byte_address) {
  const uint32_t word = byte_address >> 1;
  const uint8_t body[] = {CMD_LOAD_ADDRESS, uint8_t(word >> 24), uint8_t(word >> 16), uint8_t(word >> 8),
                          uint8_t(word)};
  this->send_(body, sizeof(body));
}

void Stk500v2Update::send_write_() {
  // The bootloader erases one page per write, from 0 on (ERASE started it
  // over): so every page, in order, and each a whole page
  uint8_t *body = this->tx_ + 5;
  body[0] = CMD_PROGRAM_FLASH_ISP;
  body[1] = this->page_size_ >> 8;
  body[2] = this->page_size_ & 0xFF;
  // Mode, delay, the ISP commands and poll values: ignored by the bootloader
  body[3] = 0xC1;
  body[4] = 10;
  body[5] = 0x40;
  body[6] = 0x4C;
  body[7] = 0x20;
  body[8] = 0x00;
  body[9] = 0x00;
  const size_t len = std::min<size_t>(this->page_size_, this->image_size_ - this->offset_);
  progmem_memcpy(body + 10, this->image_ + this->offset_, len);
  memset(body + 10 + len, 0xFF, this->page_size_ - len);
  this->send_(body, 10 + this->page_size_);
}

void Stk500v2Update::send_read_() {
  // Words, so an even count
  const size_t len = (std::min<size_t>(this->page_size_, this->image_size_ - this->offset_) + 1) & ~size_t(1);
  const uint8_t body[] = {CMD_READ_FLASH_ISP, uint8_t(len >> 8), uint8_t(len & 0xFF), 0x20};
  this->send_(body, sizeof(body));
}

void Stk500v2Update::set_progress_() {
  // Writing is the first half, verifying the second
  const uint32_t done = this->offset_ + (this->phase_ >= Phase::VERIFY_ADDRESS ? this->image_size_ : 0);
  const uint8_t progress = done * 100 / (2 * this->image_size_);
  if (progress != this->last_progress_ && (progress % 5 == 0 || progress == 100)) {
    this->last_progress_ = progress;
    this->update_info_.progress = progress;
    this->publish_state();
  }
}

void Stk500v2Update::handle_reply_(const uint8_t *body, size_t len) {
  if (len < 2 || body[1] != STATUS_CMD_OK) {
    // CMD_CHIP_ERASE_ISP answers STATUS_CMD_FAILED on purpose (Arduino
    // issue 543), having reset the page it erases next all the same
    if (this->phase_ != Phase::ERASE) {
      this->fail_attempt_("the bootloader refused a command");
      return;
    }
  }

  switch (this->phase_) {
    case Phase::SYNC: {
      if (body[0] != CMD_SIGN_ON) {
        return;
      }
      ESP_LOGD(TAG, "In the bootloader (attempt %u)", this->attempt_);
      this->phase_ = Phase::SIGNATURE;
      this->read_signature_ = 0;
      this->signature_index_ = 0;
      const uint8_t request[] = {CMD_READ_SIGNATURE_ISP, 4, 0x30, 0x00, 0, 0x00};
      this->send_(request, sizeof(request));
      break;
    }
    case Phase::SIGNATURE: {
      if (len < 3) {
        this->fail_attempt_("short signature reply");
        return;
      }
      this->read_signature_ = (this->read_signature_ << 8) | body[2];
      if (++this->signature_index_ < 3) {
        const uint8_t request[] = {CMD_READ_SIGNATURE_ISP, 4, 0x30, 0x00, this->signature_index_, 0x00};
        this->send_(request, sizeof(request));
        break;
      }
      if (this->read_signature_ != this->signature_) {
        ESP_LOGE(TAG, "Signature is 0x%06" PRIX32 ", expected 0x%06" PRIX32, this->read_signature_,
                 this->signature_);
        // Not the AVR this image is for: no retries
        this->fail_attempt_("wrong device signature", true);
        return;
      }
      this->phase_ = Phase::PROGMODE;
      // Timing and ISP command bytes avrdude sends; the bootloader ignores them
      const uint8_t request[] = {CMD_ENTER_PROGMODE_ISP, 200, 100, 25, 32, 0, 0x53, 3, 0xAC, 0x53, 0x00, 0x00};
      this->send_(request, sizeof(request));
      break;
    }
    case Phase::PROGMODE: {
      this->phase_ = Phase::ERASE;
      const uint8_t request[] = {CMD_CHIP_ERASE_ISP, 9, 0, 0xAC, 0x80, 0x00, 0x00};
      this->send_(request, sizeof(request));
      break;
    }
    case Phase::ERASE:
      this->phase_ = Phase::WRITE_ADDRESS;
      this->send_load_address_(0);
      break;
    case Phase::WRITE_ADDRESS:
      this->phase_ = Phase::WRITE;
      this->offset_ = 0;
      this->send_write_();
      break;
    case Phase::WRITE:
      this->offset_ += this->page_size_;
      if (this->offset_ < this->image_size_) {
        this->set_progress_();
        this->send_write_();
        break;
      }
      this->phase_ = Phase::VERIFY_ADDRESS;
      this->offset_ = 0;
      this->send_load_address_(0);
      break;
    case Phase::VERIFY_ADDRESS:
      this->phase_ = Phase::VERIFY;
      this->send_read_();
      break;
    case Phase::VERIFY: {
      const size_t want = std::min<size_t>(this->page_size_, this->image_size_ - this->offset_);
      const size_t count = (want + 1) & ~size_t(1);
      if (len != count + 3) {
        this->fail_attempt_("short read");
        return;
      }
      for (size_t i = 0; i < want; i++) {
        if (body[2 + i] != progmem_read_byte(this->image_ + this->offset_ + i)) {
          ESP_LOGW(TAG, "Mismatch at 0x%05" PRIX32, uint32_t(this->offset_ + i));
          this->fail_attempt_("verify failed");
          return;
        }
      }
      this->offset_ += this->page_size_;
      this->set_progress_();
      if (this->offset_ < this->image_size_) {
        this->send_read_();
        break;
      }
      this->phase_ = Phase::LEAVE;
      const uint8_t request[] = {CMD_LEAVE_PROGMODE_ISP, 1, 1};
      this->send_(request, sizeof(request));
      break;
    }
    case Phase::LEAVE:
      // The bootloader starts the application now
      this->finish_flash_();
      break;
    default:
      break;
  }
}

}  // namespace esphome::stk500v2
