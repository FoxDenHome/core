#pragma once

// Plain C++ (no ESPHome or IDF headers) so it can be tested on a PC.

#include <cmath>
#include <cstdint>
#include <string>

namespace esphome {
namespace apc_ups {

// Everything read from the UPS. Numbers are in the units noted; flags are 0/1.
enum UpsValue : uint8_t {
  BATTERY_CHARGE,           // %
  BATTERY_RUNTIME,          // s
  BATTERY_VOLTAGE,          // V
  BATTERY_VOLTAGE_NOMINAL,  // V
  BATTERY_TEMPERATURE,      // °C
  INPUT_VOLTAGE,            // V
  INPUT_FREQUENCY,          // Hz
  INPUT_TRANSFER_LOW,       // V
  INPUT_TRANSFER_HIGH,      // V
  OUTPUT_VOLTAGE,           // V
  OUTPUT_FREQUENCY,         // Hz
  OUTPUT_CURRENT,           // A
  LOAD,                     // % of rated power
  POWER,                    // W; reported by bigger units, else load × rated power
  POWER_NOMINAL,            // W
  TEST_RESULT,              // HID Test: 1 passed, 2 warning, 3 error, 4 aborted, 5 in progress, 6 none
  BATTERY_DATE,             // HID date: (year - 1980) << 9 | month << 5 | day

  // Flags
  AC_PRESENT,
  CHARGING,
  DISCHARGING,
  FULLY_CHARGED,
  BELOW_CAPACITY_LIMIT,
  TIME_LIMIT_EXPIRED,
  SHUTDOWN_IMMINENT,
  NEED_REPLACEMENT,
  OVERLOAD,
  BOOST,
  BUCK,
  COMMUNICATION_LOST,

  UPS_VALUE_COUNT,
};

enum HidTestResult : uint8_t {
  TEST_PASSED = 1,
  TEST_WARNING = 2,
  TEST_ERROR = 3,
  TEST_ABORTED = 4,
  TEST_IN_PROGRESS = 5,
  TEST_NONE = 6,
};

struct UpsSnapshot {
  bool connected{false};
  float values[UPS_VALUE_COUNT];
  std::string manufacturer;
  std::string model;
  std::string firmware;
  std::string serial;
  std::string name;  // what the UPS is called here (the ESPHome friendly name)
  // How long it has been on battery, 0 while on line power
  uint32_t on_battery_seconds{0};

  UpsSnapshot() { this->clear(); }
  void clear() {
    for (auto &v : this->values)
      v = NAN;
  }
  bool has(UpsValue v) const { return this->connected && !std::isnan(this->values[v]); }
  float get(UpsValue v) const { return this->connected ? this->values[v] : NAN; }
  bool flag(UpsValue v) const { return this->has(v) && this->values[v] > 0.5f; }

  bool on_battery() const {
    // Some models only have one of the two
    return this->flag(DISCHARGING) || (this->has(AC_PRESENT) && !this->flag(AC_PRESENT));
  }
  bool low_battery() const { return this->flag(BELOW_CAPACITY_LIMIT) || this->flag(SHUTDOWN_IMMINENT) ||
                                    this->flag(TIME_LIMIT_EXPIRED); }
};

}  // namespace apc_ups
}  // namespace esphome
