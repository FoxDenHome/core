#include "ups_hid.h"

namespace esphome {
namespace apc_ups {

// HID usages: (page << 16) | id. Power Device page 0x84, Battery System page 0x85.
static constexpr uint32_t PRESENT_STATUS = 0x840002;
static constexpr uint32_t BATTERY = 0x840012;
static constexpr uint32_t POWER_CONVERTER = 0x840016;
static constexpr uint32_t INPUT = 0x84001A;
static constexpr uint32_t OUTPUT = 0x84001C;
static constexpr uint32_t POWER_SUMMARY = 0x840024;
static constexpr uint32_t VOLTAGE = 0x840030;
static constexpr uint32_t CURRENT = 0x840031;
static constexpr uint32_t FREQUENCY = 0x840032;
static constexpr uint32_t ACTIVE_POWER = 0x840034;
static constexpr uint32_t PERCENT_LOAD = 0x840035;
static constexpr uint32_t TEMPERATURE = 0x840036;
static constexpr uint32_t CONFIG_VOLTAGE = 0x840040;
static constexpr uint32_t CONFIG_ACTIVE_POWER = 0x840044;
static constexpr uint32_t LOW_VOLTAGE_TRANSFER = 0x840053;
static constexpr uint32_t HIGH_VOLTAGE_TRANSFER = 0x840054;
static constexpr uint32_t TEST = 0x840058;
static constexpr uint32_t OVERLOAD_FLAG = 0x840065;
static constexpr uint32_t SHUTDOWN_IMMINENT_FLAG = 0x840069;
static constexpr uint32_t BOOST_FLAG = 0x84006E;
static constexpr uint32_t BUCK_FLAG = 0x84006F;
static constexpr uint32_t COMMUNICATION_LOST_FLAG = 0x840073;
static constexpr uint32_t BELOW_REMAINING_CAPACITY_LIMIT = 0x850042;
static constexpr uint32_t REMAINING_TIME_LIMIT_EXPIRED = 0x850043;
static constexpr uint32_t CHARGING_FLAG = 0x850044;
static constexpr uint32_t DISCHARGING_FLAG = 0x850045;
static constexpr uint32_t FULLY_CHARGED_FLAG = 0x850046;
static constexpr uint32_t NEED_REPLACEMENT_FLAG = 0x85004B;
static constexpr uint32_t REMAINING_CAPACITY = 0x850066;
static constexpr uint32_t RUN_TIME_TO_EMPTY = 0x850068;
static constexpr uint32_t MANUFACTURER_DATE = 0x850085;
static constexpr uint32_t AC_PRESENT_FLAG = 0x8500D0;

// Where each value can live, best first, matched against the end of a field's usage path.
// Mostly the paths NUT's apc-hid subdriver uses; Back-UPS and Smart-UPS put some values in
// different collections (Back-UPS also has some flags straight under PowerSummary, outside
// PresentStatus). The first candidate that matches any field wins.
struct Candidate {
  UpsValue value;
  uint8_t length;
  uint32_t path[3];
};

static const Candidate CANDIDATES[] = {
    {BATTERY_CHARGE, 2, {POWER_SUMMARY, REMAINING_CAPACITY}},
    {BATTERY_CHARGE, 2, {BATTERY, REMAINING_CAPACITY}},
    {BATTERY_RUNTIME, 2, {POWER_SUMMARY, RUN_TIME_TO_EMPTY}},
    {BATTERY_RUNTIME, 2, {BATTERY, RUN_TIME_TO_EMPTY}},
    {BATTERY_VOLTAGE, 2, {BATTERY, VOLTAGE}},
    {BATTERY_VOLTAGE, 2, {POWER_SUMMARY, VOLTAGE}},
    {BATTERY_VOLTAGE_NOMINAL, 2, {BATTERY, CONFIG_VOLTAGE}},
    {BATTERY_VOLTAGE_NOMINAL, 2, {POWER_SUMMARY, CONFIG_VOLTAGE}},
    {BATTERY_TEMPERATURE, 2, {BATTERY, TEMPERATURE}},
    {BATTERY_TEMPERATURE, 2, {POWER_SUMMARY, TEMPERATURE}},
    {INPUT_VOLTAGE, 2, {INPUT, VOLTAGE}},
    {INPUT_FREQUENCY, 2, {INPUT, FREQUENCY}},
    {INPUT_TRANSFER_LOW, 2, {INPUT, LOW_VOLTAGE_TRANSFER}},
    {INPUT_TRANSFER_HIGH, 2, {INPUT, HIGH_VOLTAGE_TRANSFER}},
    {OUTPUT_VOLTAGE, 2, {OUTPUT, VOLTAGE}},
    {OUTPUT_FREQUENCY, 2, {OUTPUT, FREQUENCY}},
    {OUTPUT_CURRENT, 2, {OUTPUT, CURRENT}},
    {LOAD, 2, {OUTPUT, PERCENT_LOAD}},
    {LOAD, 2, {POWER_CONVERTER, PERCENT_LOAD}},
    {LOAD, 2, {POWER_SUMMARY, PERCENT_LOAD}},
    {POWER, 2, {OUTPUT, ACTIVE_POWER}},
    {POWER_NOMINAL, 2, {OUTPUT, CONFIG_ACTIVE_POWER}},
    {POWER_NOMINAL, 2, {POWER_CONVERTER, CONFIG_ACTIVE_POWER}},
    {POWER_NOMINAL, 2, {POWER_SUMMARY, CONFIG_ACTIVE_POWER}},
    {TEST_RESULT, 2, {BATTERY, TEST}},
    {BATTERY_DATE, 2, {BATTERY, MANUFACTURER_DATE}},
    {BATTERY_DATE, 2, {POWER_SUMMARY, MANUFACTURER_DATE}},
    {AC_PRESENT, 3, {POWER_SUMMARY, PRESENT_STATUS, AC_PRESENT_FLAG}},
    {AC_PRESENT, 2, {PRESENT_STATUS, AC_PRESENT_FLAG}},
    {AC_PRESENT, 2, {POWER_SUMMARY, AC_PRESENT_FLAG}},
    {CHARGING, 3, {POWER_SUMMARY, PRESENT_STATUS, CHARGING_FLAG}},
    {CHARGING, 2, {PRESENT_STATUS, CHARGING_FLAG}},
    {CHARGING, 2, {POWER_SUMMARY, CHARGING_FLAG}},
    {DISCHARGING, 3, {POWER_SUMMARY, PRESENT_STATUS, DISCHARGING_FLAG}},
    {DISCHARGING, 2, {PRESENT_STATUS, DISCHARGING_FLAG}},
    {DISCHARGING, 2, {POWER_SUMMARY, DISCHARGING_FLAG}},
    {FULLY_CHARGED, 3, {POWER_SUMMARY, PRESENT_STATUS, FULLY_CHARGED_FLAG}},
    {FULLY_CHARGED, 2, {PRESENT_STATUS, FULLY_CHARGED_FLAG}},
    {FULLY_CHARGED, 2, {POWER_SUMMARY, FULLY_CHARGED_FLAG}},
    {BELOW_CAPACITY_LIMIT, 3, {POWER_SUMMARY, PRESENT_STATUS, BELOW_REMAINING_CAPACITY_LIMIT}},
    {BELOW_CAPACITY_LIMIT, 2, {PRESENT_STATUS, BELOW_REMAINING_CAPACITY_LIMIT}},
    {BELOW_CAPACITY_LIMIT, 2, {POWER_SUMMARY, BELOW_REMAINING_CAPACITY_LIMIT}},
    {TIME_LIMIT_EXPIRED, 3, {POWER_SUMMARY, PRESENT_STATUS, REMAINING_TIME_LIMIT_EXPIRED}},
    {TIME_LIMIT_EXPIRED, 2, {PRESENT_STATUS, REMAINING_TIME_LIMIT_EXPIRED}},
    {TIME_LIMIT_EXPIRED, 2, {POWER_SUMMARY, REMAINING_TIME_LIMIT_EXPIRED}},
    {SHUTDOWN_IMMINENT, 3, {POWER_SUMMARY, PRESENT_STATUS, SHUTDOWN_IMMINENT_FLAG}},
    {SHUTDOWN_IMMINENT, 2, {PRESENT_STATUS, SHUTDOWN_IMMINENT_FLAG}},
    {SHUTDOWN_IMMINENT, 2, {POWER_SUMMARY, SHUTDOWN_IMMINENT_FLAG}},
    {NEED_REPLACEMENT, 3, {POWER_SUMMARY, PRESENT_STATUS, NEED_REPLACEMENT_FLAG}},
    {NEED_REPLACEMENT, 2, {PRESENT_STATUS, NEED_REPLACEMENT_FLAG}},
    {NEED_REPLACEMENT, 2, {POWER_SUMMARY, NEED_REPLACEMENT_FLAG}},
    {OVERLOAD, 3, {POWER_SUMMARY, PRESENT_STATUS, OVERLOAD_FLAG}},
    {OVERLOAD, 2, {PRESENT_STATUS, OVERLOAD_FLAG}},
    {OVERLOAD, 2, {POWER_SUMMARY, OVERLOAD_FLAG}},
    {BOOST, 3, {POWER_SUMMARY, PRESENT_STATUS, BOOST_FLAG}},
    {BOOST, 2, {PRESENT_STATUS, BOOST_FLAG}},
    {BOOST, 2, {POWER_SUMMARY, BOOST_FLAG}},
    {BUCK, 3, {POWER_SUMMARY, PRESENT_STATUS, BUCK_FLAG}},
    {BUCK, 2, {PRESENT_STATUS, BUCK_FLAG}},
    {BUCK, 2, {POWER_SUMMARY, BUCK_FLAG}},
    {COMMUNICATION_LOST, 3, {POWER_SUMMARY, PRESENT_STATUS, COMMUNICATION_LOST_FLAG}},
    {COMMUNICATION_LOST, 2, {PRESENT_STATUS, COMMUNICATION_LOST_FLAG}},
    {COMMUNICATION_LOST, 2, {POWER_SUMMARY, COMMUNICATION_LOST_FLAG}},
};

const char *const UPS_VALUE_NAMES[UPS_VALUE_COUNT] = {
    "battery charge",   "battery runtime",  "battery voltage", "nominal battery voltage",
    "battery temperature", "input voltage", "input frequency", "low transfer voltage",
    "high transfer voltage", "output voltage", "output frequency", "output current",
    "load",             "power",            "nominal power",   "self test result",
    "battery date",     "AC present",       "charging",        "discharging",
    "fully charged",    "below capacity limit", "runtime limit expired", "shutdown imminent",
    "need replacement", "overload",         "boost",           "buck",
    "communication lost",
};

static bool is_flag(UpsValue value) { return value >= AC_PRESENT; }

std::vector<UpsBinding> bind_ups_values(const HidDescriptor &hid, bool found[UPS_VALUE_COUNT]) {
  std::vector<UpsBinding> bindings;
  for (size_t v = 0; v < UPS_VALUE_COUNT; v++)
    found[v] = false;
  for (const auto &candidate : CANDIDATES) {
    if (found[candidate.value])
      continue;
    // Every matching field: a value is often in both an Input and a Feature report
    for (size_t i = 0; i < hid.fields.size(); i++) {
      const HidField &field = hid.fields[i];
      if (field.report_type == HID_OUTPUT || !path_ends_with(field.path, candidate.path, candidate.length))
        continue;
      bindings.push_back({candidate.value, uint16_t(i)});
      found[candidate.value] = true;
    }
  }
  return bindings;
}

void apply_ups_report(const HidDescriptor &hid, const std::vector<UpsBinding> &bindings, uint8_t type,
                      const uint8_t *data, size_t len, float *values) {
  uint8_t id = 0;
  if (hid.uses_report_ids) {
    if (len < 1)
      return;
    id = *data++;
    len--;
  }
  for (const auto &binding : bindings) {
    const HidField &field = hid.fields[binding.field];
    int32_t raw;
    if (field.report_type != type || field.report_id != id || !field.extract(data, len, raw))
      continue;
    float value;
    if (is_flag(binding.value)) {
      value = raw != 0 ? 1.0f : 0.0f;
    } else if (binding.value == TEST_RESULT || binding.value == BATTERY_DATE) {
      value = raw;
    } else {
      value = field.to_physical(raw);
      // HID temperatures are in kelvin
      if (binding.value == BATTERY_TEMPERATURE && value > 150.0f)
        value -= 273.15f;
    }
    values[binding.value] = value;
  }
}

}  // namespace apc_ups
}  // namespace esphome
