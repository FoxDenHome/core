#pragma once

#include "esphome/core/component.h"
#include "esphome/core/defines.h"
#include "esphome/core/helpers.h"
#include "esphome/components/usb_host/usb_host.h"
#ifdef USE_SENSOR
#include "esphome/components/sensor/sensor.h"
#endif
#ifdef USE_BINARY_SENSOR
#include "esphome/components/binary_sensor/binary_sensor.h"
#endif
#ifdef USE_TEXT_SENSOR
#include "esphome/components/text_sensor/text_sensor.h"
#endif

#include "hid_parser.h"
#include "ups_data.h"
#include "ups_hid.h"

#include <atomic>
#include <mutex>
#include <string>
#include <vector>

namespace esphome {
namespace apc_ups {

class SnmpAgent;

enum BinaryKind : uint8_t {
  BINARY_CONNECTED,       // talking to the UPS over USB
  BINARY_ONLINE,          // running on line power
  BINARY_CHARGING,
  BINARY_LOW_BATTERY,
  BINARY_REPLACE_BATTERY,
  BINARY_OVERLOAD,
  BINARY_KIND_COUNT,
};

enum TextKind : uint8_t {
  TEXT_STATUS,
  TEXT_MODEL,
  TEXT_FIRMWARE,
  TEXT_SERIAL,
  TEXT_MANUFACTURER,
  TEXT_SELF_TEST_RESULT,
  TEXT_BATTERY_DATE,
  TEXT_KIND_COUNT,
};

// APC UPS on the USB host port, speaking the HID Power Device class (what NUT's usbhid-ups
// and apcupsd use). The report descriptor is parsed to find where each value lives, since
// report IDs differ between APC models. Values are polled with GET_REPORT, and the
// interrupt endpoint's input reports update them as soon as the UPS sends a change.
class ApcUps : public usb_host::USBClient {
 public:
  ApcUps(uint16_t vid, uint16_t pid) : USBClient(vid, pid) {}

  void setup() override;
  void loop() override;
  void dump_config() override;

  void set_update_interval(uint32_t ms) { this->update_interval_ = ms; }
  void set_name(const std::string &name) { this->snapshot_.name = name; }
  void set_snmp_agent(SnmpAgent *agent) { this->snmp_ = agent; }
#ifdef USE_SENSOR
  void set_sensor(UpsValue value, sensor::Sensor *sensor) { this->sensors_[value] = sensor; }
#endif
#ifdef USE_BINARY_SENSOR
  void set_binary_sensor(BinaryKind kind, binary_sensor::BinarySensor *sensor) { this->binary_sensors_[kind] = sensor; }
#endif
#ifdef USE_TEXT_SENSOR
  void set_text_sensor(TextKind kind, text_sensor::TextSensor *sensor) { this->text_sensors_[kind] = sensor; }
#endif

  const UpsSnapshot &get_snapshot() const { return this->snapshot_; }

 protected:
  enum class Phase : uint8_t {
    IDLE,             // no UPS
    READ_DESCRIPTOR,  // fetching the HID report descriptor
    POLL,             // working through poll_reports_
    WAIT,             // waiting for the next poll round
    FAILED,           // UPS connected but unusable (until it's replugged)
  };

  struct PollReport {
    uint8_t type;
    uint8_t id;
    uint8_t failures;
  };

  void on_connected() override;
  void on_disconnected() override;

  bool submit_control_(uint8_t request_type, uint8_t request, uint16_t value, uint16_t index, uint16_t length);
  static void control_done_(usb_transfer_t *transfer);
  void handle_control_();
  void start_descriptor_();
  void bind_values_();
  void poll_next_();
  void start_reading_();
  void handle_report_(uint8_t type, const uint8_t *data, size_t len);
  void finish_round_();
  void publish_();
  void check_traps_(const UpsSnapshot &before);
  std::string status_text_() const;

  uint32_t update_interval_{5000};
  Phase phase_{Phase::IDLE};

  // HID interface
  uint8_t interface_{0};
  uint8_t in_ep_{0};
  uint16_t in_size_{0};
  uint16_t descriptor_length_{0};
  bool interface_claimed_{false};

  // Our own control transfer: report descriptors can be bigger than the usb_host transfer
  // slots, which are only max_packet_size long. One request at a time.
  usb_transfer_t *control_{nullptr};
  std::atomic<bool> control_busy_{false};
  std::atomic<bool> control_done_flag_{false};
  uint16_t control_value_{0};  // wValue of the request in flight
  uint8_t descriptor_attempts_{0};

  // Input reports from the interrupt endpoint, handed over from the USB task
  std::atomic<bool> reading_{false};
  std::mutex input_lock_;
  std::vector<std::vector<uint8_t>> input_reports_;
  uint32_t last_read_attempt_{0};

  HidDescriptor hid_;
  std::vector<UpsBinding> bindings_;
  std::vector<PollReport> poll_reports_;
  size_t poll_index_{0};
  uint32_t round_started_{0};
  bool round_complete_{false};  // at least one full round since connecting

  UpsSnapshot snapshot_;
  UpsSnapshot published_;
  bool published_once_{false};
  bool ever_connected_{false};
  uint32_t on_battery_since_{0};

  SnmpAgent *snmp_{nullptr};

#ifdef USE_SENSOR
  sensor::Sensor *sensors_[UPS_VALUE_COUNT]{};
#endif
#ifdef USE_BINARY_SENSOR
  binary_sensor::BinarySensor *binary_sensors_[BINARY_KIND_COUNT]{};
#endif
#ifdef USE_TEXT_SENSOR
  text_sensor::TextSensor *text_sensors_[TEXT_KIND_COUNT]{};
#endif
};

}  // namespace apc_ups
}  // namespace esphome
