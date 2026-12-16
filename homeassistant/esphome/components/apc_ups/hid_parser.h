#pragma once

// Plain C++ (no ESPHome or IDF headers) so it can be tested on a PC.

#include <cstddef>
#include <cstdint>
#include <vector>

namespace esphome {
namespace apc_ups {

// HID report types, as used in GET_REPORT's wValue high byte
enum HidReportType : uint8_t {
  HID_INPUT = 1,
  HID_OUTPUT = 2,
  HID_FEATURE = 3,
};

// One value in a report: a variable item, after splitting Report Count into single fields
struct HidField {
  uint8_t report_type;
  uint8_t report_id;  // 0 when the device doesn't use report IDs
  uint16_t bit_offset;  // from the start of the report data, after the report ID byte
  uint8_t bit_size;
  int8_t unit_exponent;
  uint32_t unit;
  int32_t logical_min;
  int32_t logical_max;
  int32_t physical_min;
  int32_t physical_max;
  // Usages of the enclosing collections, outermost first, then the field's own usage.
  // Each is (usage page << 16) | usage id.
  std::vector<uint32_t> path;

  // Raw logical value out of a report (data starts after the report ID byte)
  bool extract(const uint8_t *data, size_t len, int32_t &out) const;
  // Logical value scaled to physical units and the unit exponent applied
  double to_physical(int32_t logical) const;
};

struct HidReportInfo {
  uint8_t report_type;
  uint8_t report_id;
  uint16_t bits;  // payload size, without the report ID byte

  size_t bytes(bool with_id) const { return (this->bits + 7) / 8 + (with_id ? 1 : 0); }
};

struct HidDescriptor {
  std::vector<HidField> fields;
  std::vector<HidReportInfo> reports;
  bool uses_report_ids{false};

  // Returns false on a malformed descriptor (what was parsed up to there is kept)
  bool parse(const uint8_t *data, size_t len);
  const HidReportInfo *find_report(uint8_t type, uint8_t id) const;
};

// Does `path` end with `suffix`?
bool path_ends_with(const std::vector<uint32_t> &path, const uint32_t *suffix, size_t suffix_len);

}  // namespace apc_ups
}  // namespace esphome
