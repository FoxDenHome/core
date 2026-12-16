#pragma once

// Maps HID Power Device fields to UPS values. Plain C++ (no ESPHome or IDF headers) so it
// can be tested on a PC against report descriptors dumped from real UPSes.

#include "hid_parser.h"
#include "ups_data.h"

#include <cstddef>
#include <cstdint>
#include <vector>

namespace esphome {
namespace apc_ups {

struct UpsBinding {
  UpsValue value;
  uint16_t field;  // index into HidDescriptor::fields
};

extern const char *const UPS_VALUE_NAMES[UPS_VALUE_COUNT];

// Finds the fields holding each value; `found` says which values this UPS reports
std::vector<UpsBinding> bind_ups_values(const HidDescriptor &hid, bool found[UPS_VALUE_COUNT]);

// Updates `values` from one report; `data` starts with the report ID if the device uses them
void apply_ups_report(const HidDescriptor &hid, const std::vector<UpsBinding> &bindings, uint8_t type,
                      const uint8_t *data, size_t len, float *values);

}  // namespace apc_ups
}  // namespace esphome
