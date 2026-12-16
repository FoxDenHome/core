#include "apc_ups.h"
#include "snmp_agent.h"
#include "ups_hid.h"

#include "esphome/core/hal.h"
#include "esphome/core/log.h"

#include <cinttypes>
#include <cmath>
#include <cstring>

namespace esphome {
namespace apc_ups {

static const char *const TAG = "apc_ups";

// HID class requests and descriptors
static constexpr uint8_t HID_GET_REPORT = 0x01;
static constexpr uint8_t USB_GET_DESCRIPTOR = 0x06;
static constexpr uint8_t HID_DESCRIPTOR = 0x21;
static constexpr uint8_t HID_REPORT_DESCRIPTOR = 0x22;
static constexpr uint8_t GET_REPORT_REQUEST_TYPE =
    usb_host::USB_DIR_IN | usb_host::USB_TYPE_CLASS | usb_host::USB_RECIP_INTERFACE;
static constexpr uint8_t GET_DESCRIPTOR_REQUEST_TYPE =
    usb_host::USB_DIR_IN | usb_host::USB_TYPE_STANDARD | usb_host::USB_RECIP_INTERFACE;

// Our control transfer's data stage. APC report descriptors are 1-2 KB.
static constexpr size_t CONTROL_DATA_SIZE = 4096;
static constexpr uint8_t DESCRIPTOR_ATTEMPTS = 5;
static constexpr uint32_t DESCRIPTOR_RETRY_MS = 1000;
static constexpr uint32_t READ_RETRY_MS = 1000;
// A report that fails this often in a row is left out of polling until the UPS reconnects
static constexpr uint8_t MAX_REPORT_FAILURES = 3;
static constexpr size_t MAX_QUEUED_INPUT = 32;


static bool same(float a, float b) { return (std::isnan(a) && std::isnan(b)) || a == b; }

static std::string trim(const std::string &s) {
  const size_t start = s.find_first_not_of(' ');
  if (start == std::string::npos)
    return "";
  return s.substr(start, s.find_last_not_of(' ') - start + 1);
}

void ApcUps::setup() {
  USBClient::setup();
  if (this->is_failed())
    return;
  if (usb_host_transfer_alloc(sizeof(usb_setup_packet_t) + CONTROL_DATA_SIZE, 0, &this->control_) != ESP_OK) {
    ESP_LOGE(TAG, "Failed to allocate the control transfer");
    this->mark_failed();
    return;
  }
  this->publish_();
}

void ApcUps::dump_config() {
  USBClient::dump_config();
  ESP_LOGCONFIG(TAG, "APC UPS:");
  ESP_LOGCONFIG(TAG, "  Update interval: %" PRIu32 " ms", this->update_interval_);
  if (this->snapshot_.connected) {
    ESP_LOGCONFIG(TAG, "  Connected: %s, serial %s", this->snapshot_.model.c_str(), this->snapshot_.serial.c_str());
  } else {
    ESP_LOGCONFIG(TAG, "  Connected: no");
  }
}

void ApcUps::on_connected() {
  this->hid_ = HidDescriptor{};
  this->bindings_.clear();
  this->poll_reports_.clear();
  this->snapshot_.clear();
  this->round_complete_ = false;

  const usb_config_desc_t *config_desc;
  if (usb_host_get_active_config_descriptor(this->device_handle_, &config_desc) != ESP_OK) {
    ESP_LOGE(TAG, "Failed to read config descriptor");
    this->disconnect();
    return;
  }

  this->in_ep_ = 0;
  this->descriptor_length_ = 0;
  int conf_offset = 0;
  for (uint8_t i = 0; i < config_desc->bNumInterfaces && this->in_ep_ == 0; i++) {
    const auto *intf = usb_parse_interface_descriptor(config_desc, i, 0, &conf_offset);
    if (intf == nullptr || intf->bInterfaceClass != USB_CLASS_HID)
      continue;
    // The HID descriptor sits between the interface and its endpoints and has the
    // report descriptor's length
    int hid_offset = conf_offset;
    const auto *hid = usb_parse_next_descriptor_of_type(reinterpret_cast<const usb_standard_desc_t *>(intf),
                                                        config_desc->wTotalLength, HID_DESCRIPTOR, &hid_offset);
    if (hid == nullptr || hid->bLength < 9)
      continue;
    const uint8_t *raw = reinterpret_cast<const uint8_t *>(hid);
    if (raw[6] != HID_REPORT_DESCRIPTOR)
      continue;
    const uint16_t length = raw[7] | (raw[8] << 8);
    for (uint8_t e = 0; e < intf->bNumEndpoints; e++) {
      int ep_offset = conf_offset;
      const auto *ep = usb_parse_endpoint_descriptor_by_index(intf, e, config_desc->wTotalLength, &ep_offset);
      if (ep == nullptr || (ep->bmAttributes & USB_BM_ATTRIBUTES_XFERTYPE_MASK) != USB_BM_ATTRIBUTES_XFER_INT ||
          !USB_EP_DESC_GET_EP_DIR(ep))
        continue;
      this->in_ep_ = ep->bEndpointAddress;
      // IN transfers must be a whole number of packets; HID reports here are short
      const uint16_t mps = USB_EP_DESC_GET_MPS(ep);
      this->in_size_ = mps;
      while (this->in_size_ < 64 && this->in_size_ + mps <= usb_host::USB_MAX_PACKET_SIZE)
        this->in_size_ += mps;
      this->interface_ = intf->bInterfaceNumber;
      this->descriptor_length_ = length;
      break;
    }
  }
  if (this->in_ep_ == 0) {
    ESP_LOGE(TAG, "No HID interface with an interrupt IN endpoint; is this a UPS?");
    this->disconnect();
    return;
  }
  if (this->descriptor_length_ > CONTROL_DATA_SIZE) {
    ESP_LOGE(TAG, "Report descriptor is %u bytes, max is %u", this->descriptor_length_, (unsigned) CONTROL_DATA_SIZE);
    this->disconnect();
    return;
  }

  if (usb_host_interface_claim(this->handle_, this->device_handle_, this->interface_, 0) != ESP_OK) {
    ESP_LOGE(TAG, "Failed to claim interface %u", this->interface_);
    this->disconnect();
    return;
  }
  this->interface_claimed_ = true;

  // APC's product string carries the firmware: "Back-UPS XS 1500G FW:866.L5 .D USB FW:L5",
  // "Smart-UPS 1500 FW:UPS 10.0 / ID=1018"
  usb_device_info_t dev_info;
  if (usb_host_device_info(this->device_handle_, &dev_info) == ESP_OK) {
    char buf[usb_host::DESC_STRING_BUF_SIZE];
    usb_host::copy_descriptor_string(dev_info.str_desc_manufacturer, buf);
    this->snapshot_.manufacturer = trim(buf);
    usb_host::copy_descriptor_string(dev_info.str_desc_serial_num, buf);
    this->snapshot_.serial = trim(buf);
    usb_host::copy_descriptor_string(dev_info.str_desc_product, buf);
    const std::string product = buf;
    const size_t fw = product.find(" FW:");
    this->snapshot_.model = trim(product.substr(0, fw));
    this->snapshot_.firmware = fw == std::string::npos ? "" : trim(product.substr(fw + 4));
  }

  ESP_LOGI(TAG, "Connected %s (serial %s), HID interface %u, IN %02X, report descriptor %u bytes",
           this->snapshot_.model.c_str(), this->snapshot_.serial.c_str(), this->interface_, this->in_ep_,
           this->descriptor_length_);
  this->phase_ = Phase::READ_DESCRIPTOR;
  this->descriptor_attempts_ = 0;
  this->round_started_ = millis() - DESCRIPTOR_RETRY_MS;
}

void ApcUps::on_disconnected() {
  if (this->interface_claimed_) {
    usb_host_endpoint_halt(this->device_handle_, this->in_ep_);
    usb_host_endpoint_flush(this->device_handle_, this->in_ep_);
    usb_host_interface_release(this->handle_, this->device_handle_, this->interface_);
    this->interface_claimed_ = false;
  }
  if (this->phase_ != Phase::IDLE)
    ESP_LOGI(TAG, "Disconnected %s", this->snapshot_.model.c_str());
  this->phase_ = Phase::IDLE;
  this->reading_ = false;
  {
    std::lock_guard<std::mutex> guard(this->input_lock_);
    this->input_reports_.clear();
  }
  this->snapshot_.connected = false;
  this->publish_();
  USBClient::on_disconnected();
}

bool ApcUps::submit_control_(uint8_t request_type, uint8_t request, uint16_t value, uint16_t index,
                             uint16_t length) {
  if (this->control_ == nullptr || this->control_busy_ || this->device_handle_ == nullptr)
    return false;
  auto *setup = reinterpret_cast<usb_setup_packet_t *>(this->control_->data_buffer);
  setup->bmRequestType = request_type;
  setup->bRequest = request;
  setup->wValue = value;
  setup->wIndex = index;
  setup->wLength = length;
  this->control_->num_bytes = sizeof(usb_setup_packet_t) + length;
  this->control_->device_handle = this->device_handle_;
  this->control_->bEndpointAddress = 0;
  this->control_->callback = &ApcUps::control_done_;
  this->control_->context = this;
  this->control_value_ = value;
  this->control_done_flag_ = false;
  this->control_busy_ = true;
  const esp_err_t err = usb_host_transfer_submit_control(this->handle_, this->control_);
  if (err != ESP_OK) {
    ESP_LOGW(TAG, "Control transfer submit failed: %s", esp_err_to_name(err));
    this->control_busy_ = false;
    return false;
  }
  return true;
}

// USB task; the result is picked up by handle_control_() in the main loop
void ApcUps::control_done_(usb_transfer_t *transfer) {
  auto *self = static_cast<ApcUps *>(transfer->context);
  self->control_done_flag_ = true;
}

void ApcUps::handle_control_() {
  if (!this->control_done_flag_)
    return;
  this->control_done_flag_ = false;
  const bool ok = this->control_->status == USB_TRANSFER_STATUS_COMPLETED;
  // actual_num_bytes counts the setup packet
  const uint8_t *data = this->control_->data_buffer + sizeof(usb_setup_packet_t);
  const size_t len = this->control_->actual_num_bytes > (int) sizeof(usb_setup_packet_t)
                         ? this->control_->actual_num_bytes - sizeof(usb_setup_packet_t)
                         : 0;
  const int status = this->control_->status;

  if (this->phase_ == Phase::READ_DESCRIPTOR) {
    if (!ok || len == 0) {
      ESP_LOGW(TAG, "Reading the report descriptor failed (status %d)", status);
    } else if (!this->hid_.parse(data, len)) {
      ESP_LOGE(TAG, "Report descriptor is malformed (%u bytes)", (unsigned) len);
      this->phase_ = Phase::FAILED;
    } else {
      this->bind_values_();
      if (this->bindings_.empty()) {
        ESP_LOGE(TAG, "No UPS values found in the report descriptor; not a HID Power Device?");
        this->phase_ = Phase::FAILED;
      } else {
        this->phase_ = Phase::POLL;
        this->poll_index_ = 0;
        this->round_started_ = millis();
        this->start_reading_();
      }
    }
  } else if (this->phase_ == Phase::POLL && this->poll_index_ < this->poll_reports_.size()) {
    PollReport &report = this->poll_reports_[this->poll_index_];
    if (ok && len > 0) {
      report.failures = 0;
      this->handle_report_(report.type, data, len);
    } else if (++report.failures == MAX_REPORT_FAILURES) {
      ESP_LOGW(TAG, "Report %u (type %u) keeps failing (status %d), no longer polling it", report.id, report.type,
               status);
    }
    this->poll_index_++;
  }
  // Only now, so the buffer isn't reused while it's being read
  this->control_busy_ = false;
}

void ApcUps::bind_values_() {
  bool bound[UPS_VALUE_COUNT]{};
  this->bindings_ = bind_ups_values(this->hid_, bound);

  // Poll every Input and Feature report that holds a value we use
  for (const auto &binding : this->bindings_) {
    const HidField &field = this->hid_.fields[binding.field];
    bool known = false;
    for (const auto &report : this->poll_reports_)
      known = known || (report.type == field.report_type && report.id == field.report_id);
    if (!known)
      this->poll_reports_.push_back({field.report_type, field.report_id, 0});
  }

  ESP_LOGI(TAG, "Report descriptor: %u fields in %u reports; polling %u reports", (unsigned) this->hid_.fields.size(),
           (unsigned) this->hid_.reports.size(), (unsigned) this->poll_reports_.size());
  for (uint8_t v = 0; v < UPS_VALUE_COUNT; v++) {
    if (bound[v]) {
      ESP_LOGD(TAG, "  Found %s", UPS_VALUE_NAMES[v]);
    } else {
      ESP_LOGD(TAG, "  Not reported: %s", UPS_VALUE_NAMES[v]);
    }
  }
  for (const auto &field : this->hid_.fields) {
    std::string path;
    char buf[12];
    for (uint32_t usage : field.path) {
      snprintf(buf, sizeof(buf), "%s%06" PRIX32, path.empty() ? "" : ".", usage);
      path += buf;
    }
    ESP_LOGV(TAG, "  Field type %u id %u bits %u+%u exp %d: %s", field.report_type, field.report_id,
             field.bit_offset, field.bit_size, field.unit_exponent, path.c_str());
  }
}

void ApcUps::poll_next_() {
  while (this->poll_index_ < this->poll_reports_.size() &&
         this->poll_reports_[this->poll_index_].failures >= MAX_REPORT_FAILURES)
    this->poll_index_++;
  if (this->poll_index_ >= this->poll_reports_.size()) {
    this->finish_round_();
    this->phase_ = Phase::WAIT;
    return;
  }
  const PollReport &report = this->poll_reports_[this->poll_index_];
  const HidReportInfo *info = this->hid_.find_report(report.type, report.id);
  const uint16_t length = info != nullptr ? info->bytes(this->hid_.uses_report_ids) : 1;
  this->submit_control_(GET_REPORT_REQUEST_TYPE, HID_GET_REPORT, (uint16_t(report.type) << 8) | report.id,
                        this->interface_, length);
}

void ApcUps::start_reading_() {
  this->reading_ = this->transfer_in(
      this->in_ep_,
      [this](const usb_host::TransferStatus &status) {
        // USB task: queue the report and immediately read the next one
        if (!status.success) {
          this->reading_ = false;
          return;
        }
        if (status.data_len > 0) {
          std::lock_guard<std::mutex> guard(this->input_lock_);
          if (this->input_reports_.size() < MAX_QUEUED_INPUT)
            this->input_reports_.emplace_back(status.data, status.data + status.data_len);
        }
        this->start_reading_();
      },
      this->in_size_);
}

void ApcUps::handle_report_(uint8_t type, const uint8_t *data, size_t len) {
  apply_ups_report(this->hid_, this->bindings_, type, data, len, this->snapshot_.values);
}

void ApcUps::finish_round_() {
  bool reports_power = false;
  for (const auto &binding : this->bindings_)
    reports_power = reports_power || binding.value == POWER;
  // Smaller units only report load in % of their rating
  if (!reports_power && !std::isnan(this->snapshot_.values[LOAD]) && !std::isnan(this->snapshot_.values[POWER_NOMINAL]))
    this->snapshot_.values[POWER] = this->snapshot_.values[LOAD] * this->snapshot_.values[POWER_NOMINAL] / 100.0f;
  this->round_complete_ = true;
  this->snapshot_.connected = true;
  this->publish_();
}

std::string ApcUps::status_text_() const {
  const UpsSnapshot &ups = this->snapshot_;
  if (!ups.connected)
    return "Disconnected";
  std::string out = ups.on_battery() ? "On battery" : "Online";
  auto add = [&out](bool on, const char *text) {
    if (on) {
      out += ", ";
      out += text;
    }
  };
  add(ups.low_battery(), "Low battery");
  add(ups.flag(CHARGING), "Charging");
  add(ups.flag(BOOST), "Boost");
  add(ups.flag(BUCK), "Trim");
  add(ups.flag(OVERLOAD), "Overload");
  add(ups.flag(NEED_REPLACEMENT), "Replace battery");
  add(ups.has(TEST_RESULT) && int(ups.get(TEST_RESULT)) == TEST_IN_PROGRESS, "Self test");
  return out;
}

void ApcUps::check_traps_(const UpsSnapshot &before) {
  if (this->snmp_ == nullptr || !this->published_once_)
    return;
  const UpsSnapshot &now = this->snapshot_;
  if (before.connected != now.connected) {
    // Not on the first connection after boot: that's no news, and the line scope would
    // record a capture for it on every reboot
    if (!now.connected) {
      this->snmp_->send_trap(TRAP_COMMUNICATION_LOST, "UPS: Communication lost.");
    } else if (this->ever_connected_) {
      this->snmp_->send_trap(TRAP_COMMUNICATION_ESTABLISHED, "UPS: Communication established.");
    }
  }
  if (!now.connected)
    return;
  if (now.on_battery() && !before.on_battery())
    this->snmp_->send_trap(TRAP_ON_BATTERY, "UPS: On battery power in response to an input power problem.");
  if (!now.on_battery() && before.connected && before.on_battery())
    this->snmp_->send_trap(TRAP_POWER_RESTORED, "UPS: No longer on battery power.");
  if (now.low_battery() && !before.low_battery())
    this->snmp_->send_trap(TRAP_LOW_BATTERY, "UPS: The battery power is too low to continue to support the load.");
  if (!now.low_battery() && before.connected && before.low_battery())
    this->snmp_->send_trap(TRAP_RETURN_FROM_LOW_BATTERY, "UPS: The battery power is no longer low.");
  if (now.flag(OVERLOAD) && !before.flag(OVERLOAD))
    this->snmp_->send_trap(TRAP_OVERLOAD, "UPS: The output load exceeds the UPS output capacity.");
  // Only when a test finishes, not for the last result read after connecting
  if (before.has(TEST_RESULT) && int(before.get(TEST_RESULT)) == TEST_IN_PROGRESS && now.has(TEST_RESULT)) {
    const int result = now.get(TEST_RESULT);
    if (result == TEST_PASSED) {
      this->snmp_->send_trap(TRAP_DIAGNOSTICS_PASSED, "UPS: Passed a self-test.");
    } else if (result == TEST_WARNING || result == TEST_ERROR) {
      this->snmp_->send_trap(TRAP_DIAGNOSTICS_FAILED, "UPS: Failed a self-test.");
    }
  }
}

void ApcUps::publish_() {
  UpsSnapshot &ups = this->snapshot_;
  const uint32_t now = millis();
  if (ups.on_battery()) {
    if (this->on_battery_since_ == 0)
      this->on_battery_since_ = now | 1;  // 0 means "on line"
    ups.on_battery_seconds = (now - this->on_battery_since_) / 1000;
  } else {
    this->on_battery_since_ = 0;
    ups.on_battery_seconds = 0;
  }

  const UpsSnapshot &before = this->published_;
  const bool force = !this->published_once_;

#ifdef USE_SENSOR
  for (uint8_t v = 0; v < UPS_VALUE_COUNT; v++) {
    auto *sensor = this->sensors_[v];
    if (sensor != nullptr && (force || !same(ups.get(UpsValue(v)), before.get(UpsValue(v)))))
      sensor->publish_state(ups.get(UpsValue(v)));
  }
#endif

#ifdef USE_BINARY_SENSOR
  auto publish_binary = [&](BinaryKind kind, bool known, bool state) {
    auto *sensor = this->binary_sensors_[kind];
    if (sensor == nullptr)
      return;
    if (!known) {
      if (force || sensor->has_state())
        sensor->invalidate_state();
    } else {
      sensor->publish_state(state);
    }
  };
  publish_binary(BINARY_CONNECTED, true, ups.connected);
  publish_binary(BINARY_ONLINE, ups.has(AC_PRESENT) || ups.has(DISCHARGING), !ups.on_battery());
  publish_binary(BINARY_CHARGING, ups.has(CHARGING), ups.flag(CHARGING));
  publish_binary(BINARY_LOW_BATTERY,
                 ups.has(BELOW_CAPACITY_LIMIT) || ups.has(SHUTDOWN_IMMINENT) || ups.has(TIME_LIMIT_EXPIRED),
                 ups.low_battery());
  publish_binary(BINARY_REPLACE_BATTERY, ups.has(NEED_REPLACEMENT), ups.flag(NEED_REPLACEMENT));
  publish_binary(BINARY_OVERLOAD, ups.has(OVERLOAD), ups.flag(OVERLOAD));
#endif

#ifdef USE_TEXT_SENSOR
  auto publish_text = [&](TextKind kind, const std::string &text) {
    auto *sensor = this->text_sensors_[kind];
    if (sensor != nullptr && (force || !sensor->has_state() || sensor->state != text))
      sensor->publish_state(text);
  };
  publish_text(TEXT_STATUS, this->status_text_());
  // Identity sticks around after a disconnect so it's clear which UPS went missing
  if (!ups.model.empty()) {
    publish_text(TEXT_MODEL, ups.model);
    publish_text(TEXT_FIRMWARE, ups.firmware);
    publish_text(TEXT_SERIAL, ups.serial);
    publish_text(TEXT_MANUFACTURER, ups.manufacturer);
  }
  if (ups.has(TEST_RESULT)) {
    static const char *const RESULTS[] = {"Unknown", "Passed", "Warning", "Error", "Aborted", "In progress", "None"};
    const int result = ups.get(TEST_RESULT);
    publish_text(TEXT_SELF_TEST_RESULT, RESULTS[result >= 1 && result <= 6 ? result : 0]);
  }
  if (ups.has(BATTERY_DATE) && ups.get(BATTERY_DATE) > 0) {
    const uint32_t date = ups.get(BATTERY_DATE);
    char buf[16];
    snprintf(buf, sizeof(buf), "%04u-%02u-%02u", unsigned(1980 + (date >> 9)), unsigned((date >> 5) & 0xF),
             unsigned(date & 0x1F));
    publish_text(TEXT_BATTERY_DATE, buf);
  }
#endif

  this->check_traps_(before);
  if (ups.connected)
    this->ever_connected_ = true;
  this->published_ = ups;
  this->published_once_ = true;
  if (this->snmp_ != nullptr)
    this->snmp_->update(ups);
}

void ApcUps::loop() {
  // Not USBClient::loop(): that turns the loop off when there are no USB events
  this->process_usb_events_();
  this->handle_control_();

  const uint32_t now = millis();
  switch (this->phase_) {
    case Phase::READ_DESCRIPTOR:
      if (!this->control_busy_ && now - this->round_started_ >= DESCRIPTOR_RETRY_MS) {
        if (this->descriptor_attempts_++ >= DESCRIPTOR_ATTEMPTS) {
          ESP_LOGE(TAG, "Giving up on the report descriptor; replug the UPS to retry");
          this->phase_ = Phase::FAILED;
          break;
        }
        this->round_started_ = now;
        this->submit_control_(GET_DESCRIPTOR_REQUEST_TYPE, USB_GET_DESCRIPTOR, uint16_t(HID_REPORT_DESCRIPTOR) << 8,
                              this->interface_, this->descriptor_length_);
      }
      break;
    case Phase::POLL:
      if (!this->control_busy_)
        this->poll_next_();
      break;
    case Phase::WAIT:
      if (now - this->round_started_ >= this->update_interval_) {
        this->round_started_ = now;
        this->poll_index_ = 0;
        this->phase_ = Phase::POLL;
      }
      break;
    default:
      break;
  }

  if (this->phase_ == Phase::POLL || this->phase_ == Phase::WAIT) {
    if (!this->reading_ && now - this->last_read_attempt_ >= READ_RETRY_MS) {
      this->last_read_attempt_ = now;
      this->start_reading_();
    }
    std::vector<std::vector<uint8_t>> reports;
    {
      std::lock_guard<std::mutex> guard(this->input_lock_);
      reports.swap(this->input_reports_);
    }
    for (const auto &report : reports)
      this->handle_report_(HID_INPUT, report.data(), report.size());
    // Status changes show up right away instead of at the next poll
    if (!reports.empty() && this->round_complete_)
      this->publish_();
  }
}

}  // namespace apc_ups
}  // namespace esphome
