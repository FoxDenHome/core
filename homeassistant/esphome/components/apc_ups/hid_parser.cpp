#include "hid_parser.h"

#include <cmath>

namespace esphome {
namespace apc_ups {

namespace {

// Item tags (HID 1.11, 6.2.2)
enum : uint8_t {
  TYPE_MAIN = 0,
  TYPE_GLOBAL = 1,
  TYPE_LOCAL = 2,

  MAIN_INPUT = 0x8,
  MAIN_OUTPUT = 0x9,
  MAIN_COLLECTION = 0xA,
  MAIN_FEATURE = 0xB,
  MAIN_END_COLLECTION = 0xC,

  GLOBAL_USAGE_PAGE = 0x0,
  GLOBAL_LOGICAL_MIN = 0x1,
  GLOBAL_LOGICAL_MAX = 0x2,
  GLOBAL_PHYSICAL_MIN = 0x3,
  GLOBAL_PHYSICAL_MAX = 0x4,
  GLOBAL_UNIT_EXPONENT = 0x5,
  GLOBAL_UNIT = 0x6,
  GLOBAL_REPORT_SIZE = 0x7,
  GLOBAL_REPORT_ID = 0x8,
  GLOBAL_REPORT_COUNT = 0x9,
  GLOBAL_PUSH = 0xA,
  GLOBAL_POP = 0xB,

  LOCAL_USAGE = 0x0,
  LOCAL_USAGE_MIN = 0x1,
  LOCAL_USAGE_MAX = 0x2,
};

// Main item flag bits
constexpr uint32_t FLAG_CONSTANT = 1 << 0;
constexpr uint32_t FLAG_VARIABLE = 1 << 1;

// Usage Min/Max ranges bigger than this are skipped (fields still take their space)
constexpr uint32_t MAX_USAGE_RANGE = 256;
constexpr size_t MAX_DEPTH = 16;

struct Globals {
  uint16_t usage_page{0};
  int32_t logical_min{0};
  int32_t logical_max_signed{0};
  uint32_t logical_max_unsigned{0};
  int32_t physical_min{0};
  int32_t physical_max_signed{0};
  uint32_t physical_max_unsigned{0};
  int8_t unit_exponent{0};
  uint32_t unit{0};
  uint32_t report_size{0};
  uint8_t report_id{0};
  uint32_t report_count{0};
};

}  // namespace

bool HidField::extract(const uint8_t *data, size_t len, int32_t &out) const {
  if (this->bit_size == 0 || this->bit_size > 32 || this->bit_offset + this->bit_size > len * 8)
    return false;
  uint32_t value = 0;
  for (uint8_t i = 0; i < this->bit_size; i++) {
    const size_t bit = this->bit_offset + i;
    if (data[bit / 8] & (1u << (bit % 8)))
      value |= 1u << i;
  }
  // Fields with a negative logical minimum are two's complement
  if (this->logical_min < 0 && this->bit_size < 32 && (value & (1u << (this->bit_size - 1))))
    value |= ~0u << this->bit_size;
  out = static_cast<int32_t>(value);
  return true;
}

double HidField::to_physical(int32_t logical) const {
  double value = logical;
  // Physical min/max both 0 (or equal) means "same as logical" (HID 1.11, 6.2.2.7)
  if (this->physical_min != this->physical_max && this->logical_max != this->logical_min) {
    value = this->physical_min + (double(logical) - this->logical_min) * (double(this->physical_max) - this->physical_min) /
                                     (double(this->logical_max) - this->logical_min);
  }
  int exponent = this->unit_exponent;
  // SI linear units are built from cm and g, so a volt (g·cm²/(s³·A)) is 10^-7 V and a watt
  // 10^-7 W. APC sends battery voltage with exponent 5 (centivolts) and line voltage with 7.
  // Convert to m and kg so results come out in V, W, A, ...
  if ((this->unit & 0xF) == 1) {
    auto nibble = [this](int n) {
      const int v = (this->unit >> (4 * n)) & 0xF;
      return v > 7 ? v - 16 : v;
    };
    exponent -= 2 * nibble(1) + 3 * nibble(2);  // length (cm), mass (g)
  }
  if (exponent != 0)
    value *= std::pow(10.0, exponent);
  return value;
}

bool HidDescriptor::parse(const uint8_t *data, size_t len) {
  this->fields.clear();
  this->reports.clear();
  this->uses_report_ids = false;

  Globals globals;
  std::vector<Globals> global_stack;
  std::vector<uint32_t> collections;
  std::vector<uint32_t> usages;
  uint32_t usage_min = 0;
  bool have_usage_min = false;

  auto full_usage = [&](uint32_t value, uint8_t size) -> uint32_t {
    // A 4-byte usage carries its own page
    return size == 4 ? value : (uint32_t(globals.usage_page) << 16) | (value & 0xFFFF);
  };

  auto report_bits = [&](uint8_t type, uint8_t id) -> uint16_t & {
    for (auto &report : this->reports) {
      if (report.report_type == type && report.report_id == id)
        return report.bits;
    }
    this->reports.push_back({type, id, 0});
    return this->reports.back().bits;
  };

  size_t pos = 0;
  while (pos < len) {
    const uint8_t prefix = data[pos++];
    if (prefix == 0xFE) {
      // Long item: size, tag, data. Nothing uses these; skip them.
      if (pos + 2 > len)
        return false;
      pos += 2 + data[pos];
      continue;
    }
    static const uint8_t SIZES[] = {0, 1, 2, 4};
    const uint8_t size = SIZES[prefix & 0x3];
    const uint8_t type = (prefix >> 2) & 0x3;
    const uint8_t tag = prefix >> 4;
    if (pos + size > len)
      return false;
    uint32_t value = 0;
    for (uint8_t i = 0; i < size; i++)
      value |= uint32_t(data[pos + i]) << (8 * i);
    pos += size;
    int32_t svalue = static_cast<int32_t>(value);
    if (size == 1)
      svalue = static_cast<int8_t>(value);
    else if (size == 2)
      svalue = static_cast<int16_t>(value);

    if (type == TYPE_MAIN) {
      if (tag == MAIN_INPUT || tag == MAIN_OUTPUT || tag == MAIN_FEATURE) {
        const uint8_t report_type = tag == MAIN_INPUT ? HID_INPUT : tag == MAIN_OUTPUT ? HID_OUTPUT : HID_FEATURE;
        uint16_t &bits = report_bits(report_type, globals.report_id);
        // Array items (APC has none we care about) and padding only take up space
        const bool data_item = !(value & FLAG_CONSTANT) && (value & FLAG_VARIABLE) && !usages.empty();
        // Max and min of a field only make sense in the same signedness as the minimum
        const int32_t logical_max =
            globals.logical_min < 0 ? globals.logical_max_signed : static_cast<int32_t>(globals.logical_max_unsigned);
        const int32_t physical_max = globals.physical_min < 0 ? globals.physical_max_signed
                                                              : static_cast<int32_t>(globals.physical_max_unsigned);
        // Cap so a broken descriptor can't make this loop forever
        for (uint32_t i = 0; i < globals.report_count && i < 4096; i++) {
          if (data_item && globals.report_size > 0 && globals.report_size <= 32) {
            HidField field;
            field.report_type = report_type;
            field.report_id = globals.report_id;
            field.bit_offset = bits;
            field.bit_size = globals.report_size;
            field.unit_exponent = globals.unit_exponent;
            field.unit = globals.unit;
            field.logical_min = globals.logical_min;
            field.logical_max = logical_max;
            field.physical_min = globals.physical_min;
            field.physical_max = physical_max;
            field.path = collections;
            field.path.push_back(usages[i < usages.size() ? i : usages.size() - 1]);
            this->fields.push_back(std::move(field));
          }
          bits += globals.report_size;
        }
      } else if (tag == MAIN_COLLECTION) {
        if (collections.size() >= MAX_DEPTH)
          return false;
        collections.push_back(usages.empty() ? 0 : usages.front());
      } else if (tag == MAIN_END_COLLECTION) {
        if (!collections.empty())
          collections.pop_back();
      }
      // Locals only last until the next main item
      usages.clear();
      have_usage_min = false;
    } else if (type == TYPE_GLOBAL) {
      switch (tag) {
        case GLOBAL_USAGE_PAGE:
          globals.usage_page = value;
          break;
        case GLOBAL_LOGICAL_MIN:
          globals.logical_min = svalue;
          break;
        case GLOBAL_LOGICAL_MAX:
          globals.logical_max_signed = svalue;
          globals.logical_max_unsigned = value;
          break;
        case GLOBAL_PHYSICAL_MIN:
          globals.physical_min = svalue;
          break;
        case GLOBAL_PHYSICAL_MAX:
          globals.physical_max_signed = svalue;
          globals.physical_max_unsigned = value;
          break;
        case GLOBAL_UNIT_EXPONENT:
          // Officially a 4-bit two's complement nibble, but some devices send a whole signed byte
          globals.unit_exponent = value <= 0xF ? (value > 7 ? int(value) - 16 : int(value)) : static_cast<int8_t>(value);
          break;
        case GLOBAL_UNIT:
          globals.unit = value;
          break;
        case GLOBAL_REPORT_SIZE:
          globals.report_size = value;
          break;
        case GLOBAL_REPORT_ID:
          globals.report_id = value;
          this->uses_report_ids = true;
          break;
        case GLOBAL_REPORT_COUNT:
          globals.report_count = value;
          break;
        case GLOBAL_PUSH:
          if (global_stack.size() >= MAX_DEPTH)
            return false;
          global_stack.push_back(globals);
          break;
        case GLOBAL_POP:
          if (global_stack.empty())
            return false;
          globals = global_stack.back();
          global_stack.pop_back();
          break;
        default:
          break;
      }
    } else if (type == TYPE_LOCAL) {
      switch (tag) {
        case LOCAL_USAGE:
          usages.push_back(full_usage(value, size));
          break;
        case LOCAL_USAGE_MIN:
          usage_min = full_usage(value, size);
          have_usage_min = true;
          break;
        case LOCAL_USAGE_MAX: {
          const uint32_t usage_max = full_usage(value, size);
          if (have_usage_min && usage_max >= usage_min && usage_max - usage_min < MAX_USAGE_RANGE) {
            for (uint32_t u = usage_min; u <= usage_max; u++)
              usages.push_back(u);
          }
          have_usage_min = false;
          break;
        }
        default:
          break;
      }
    }
  }
  return true;
}

const HidReportInfo *HidDescriptor::find_report(uint8_t type, uint8_t id) const {
  for (const auto &report : this->reports) {
    if (report.report_type == type && report.report_id == id)
      return &report;
  }
  return nullptr;
}

bool path_ends_with(const std::vector<uint32_t> &path, const uint32_t *suffix, size_t suffix_len) {
  if (suffix_len > path.size())
    return false;
  const size_t start = path.size() - suffix_len;
  for (size_t i = 0; i < suffix_len; i++) {
    if (path[start + i] != suffix[i])
      return false;
  }
  return true;
}

}  // namespace apc_ups
}  // namespace esphome
