#include "snmp_mib.h"

#include <algorithm>
#include <cmath>
#include <cstdio>
#include <cstring>

namespace esphome {
namespace apc_ups {

namespace {

using Bytes = std::vector<uint8_t>;
using Oid = std::vector<uint32_t>;

// BER tags
constexpr uint8_t TAG_INTEGER = 0x02;
constexpr uint8_t TAG_OCTET_STRING = 0x04;
constexpr uint8_t TAG_NULL = 0x05;
constexpr uint8_t TAG_OID = 0x06;
constexpr uint8_t TAG_SEQUENCE = 0x30;
constexpr uint8_t TAG_IP_ADDRESS = 0x40;
constexpr uint8_t TAG_GAUGE32 = 0x42;
constexpr uint8_t TAG_TIMETICKS = 0x43;

constexpr uint8_t PDU_GET = 0xA0;
constexpr uint8_t PDU_GET_NEXT = 0xA1;
constexpr uint8_t PDU_RESPONSE = 0xA2;
constexpr uint8_t PDU_SET = 0xA3;
constexpr uint8_t PDU_TRAP_V1 = 0xA4;
constexpr uint8_t PDU_GET_BULK = 0xA5;

// SNMPv2 exceptions, in place of a value
constexpr uint8_t NO_SUCH_OBJECT = 0x80;
constexpr uint8_t END_OF_MIB_VIEW = 0x82;

constexpr int64_t VERSION_1 = 0;
constexpr int64_t VERSION_2C = 1;

constexpr int ERR_NONE = 0;
constexpr int ERR_TOO_BIG = 1;
constexpr int ERR_NO_SUCH_NAME = 2;
constexpr int ERR_NOT_WRITABLE = 17;

// Keeps responses inside one Ethernet frame, IP and UDP headers included
constexpr size_t MAX_RESPONSE = 1400;
constexpr uint32_t MAX_REPETITIONS = 64;
constexpr size_t MAX_VARBINDS = 64;

const Oid OID_APC_ENTERPRISE{1, 3, 6, 1, 4, 1, 318};
// mtrapargsString, the message APC's cards put in every trap
const Oid OID_MTRAPARGS_STRING{1, 3, 6, 1, 4, 1, 318, 2, 3, 3, 0};
// PowerNet-MIB hardware(3).ups(2). The cards report a model-specific OID under this,
// which nothing reading the MIB below relies on.
const Oid OID_SYS_OBJECT_ID{1, 3, 6, 1, 4, 1, 318, 1, 3, 2};

// A window over BER-encoded bytes; next() splits off one TLV.
struct Ber {
  const uint8_t *p;
  const uint8_t *end;

  bool empty() const { return this->p >= this->end; }
  size_t size() const { return this->end - this->p; }

  bool next(uint8_t &tag, Ber &value) {
    if (this->size() < 2)
      return false;
    tag = *this->p++;
    size_t len = *this->p++;
    if (len & 0x80) {
      size_t n = len & 0x7F;
      if (n == 0 || n > 4 || this->size() < n)
        return false;
      len = 0;
      while (n--)
        len = (len << 8) | *this->p++;
    }
    if (this->size() < len)
      return false;
    value = {this->p, this->p + len};
    this->p += len;
    return true;
  }

  bool expect(uint8_t want, Ber &value) {
    uint8_t tag;
    return this->next(tag, value) && tag == want;
  }
};

int64_t ber_int(const Ber &v) {
  if (v.empty())
    return 0;
  uint64_t out = (v.p[0] & 0x80) ? ~0ULL : 0;  // sign-extend
  for (const uint8_t *q = v.p; q < v.end && q < v.p + 8; q++)
    out = (out << 8) | *q;
  return (int64_t) out;
}

bool ber_oid(const Ber &v, Oid &out) {
  out.clear();
  if (v.empty())
    return true;
  if (v.end[-1] & 0x80)
    return false;
  uint32_t arc = 0;
  bool first = true;
  for (const uint8_t *q = v.p; q < v.end; q++) {
    if (arc >> 25)
      return false;  // wouldn't fit 32 bits
    arc = (arc << 7) | (*q & 0x7F);
    if (*q & 0x80)
      continue;
    if (first) {
      // The first sub-identifier packs the first two arcs
      const uint32_t top = arc < 40 ? 0 : arc < 80 ? 1 : 2;
      out.push_back(top);
      out.push_back(arc - top * 40);
      first = false;
    } else {
      out.push_back(arc);
    }
    arc = 0;
  }
  return true;
}

void put_tlv(Bytes &out, uint8_t tag, const uint8_t *data, size_t len) {
  out.push_back(tag);
  if (len < 0x80) {
    out.push_back(len);
  } else if (len < 0x100) {
    out.push_back(0x81);
    out.push_back(len);
  } else {
    out.push_back(0x82);
    out.push_back(len >> 8);
    out.push_back(len & 0xFF);
  }
  out.insert(out.end(), data, data + len);
}

void put_tlv(Bytes &out, uint8_t tag, const Bytes &content) { put_tlv(out, tag, content.data(), content.size()); }

// Minimal two's complement; unsigned types (Gauge32, TimeTicks) go through here too and
// get a leading zero byte when their top bit is set
void put_int(Bytes &out, int64_t value, uint8_t tag = TAG_INTEGER) {
  uint8_t buf[8];
  for (int i = 0; i < 8; i++)
    buf[i] = uint8_t(uint64_t(value) >> (8 * (7 - i)));
  size_t start = 0;
  while (start < 7 && ((buf[start] == 0x00 && !(buf[start + 1] & 0x80)) ||
                       (buf[start] == 0xFF && (buf[start + 1] & 0x80))))
    start++;
  put_tlv(out, tag, buf + start, 8 - start);
}

void put_oid(Bytes &out, const Oid &oid) {
  Bytes content;
  auto arc = [&content](uint32_t value) {
    uint8_t tmp[5];
    int n = 0;
    do {
      tmp[n++] = value & 0x7F;
      value >>= 7;
    } while (value);
    while (n--)
      content.push_back(tmp[n] | (n ? 0x80 : 0));
  };
  if (oid.size() >= 2) {
    arc(oid[0] * 40 + oid[1]);
    for (size_t i = 2; i < oid.size(); i++)
      arc(oid[i]);
  } else if (oid.size() == 1) {
    arc(oid[0] * 40);
  }
  put_tlv(out, TAG_OID, content);
}

struct Value {
  uint8_t tag{TAG_NULL};
  int64_t num{0};
  std::string str;
  Oid oid;
};

void put_value(Bytes &out, const Value &value) {
  switch (value.tag) {
    case TAG_OCTET_STRING:
      put_tlv(out, TAG_OCTET_STRING, reinterpret_cast<const uint8_t *>(value.str.data()), value.str.size());
      break;
    case TAG_OID:
      put_oid(out, value.oid);
      break;
    case TAG_NULL:
    case NO_SUCH_OBJECT:
    case END_OF_MIB_VIEW:
      put_tlv(out, value.tag, nullptr, 0);
      break;
    default:
      put_int(out, value.num, value.tag);
      break;
  }
}

void put_varbind(Bytes &out, const Oid &oid, const Value &value) {
  Bytes bind;
  put_oid(bind, oid);
  put_value(bind, value);
  put_tlv(out, TAG_SEQUENCE, bind);
}

// ---- The MIB ----

struct Ctx {
  const SnmpSystem &system;
  const UpsSnapshot &ups;
  uint32_t uptime;
};

using Getter = bool (*)(const Ctx &, Value &);

struct Entry {
  Oid oid;
  Getter get;
};

bool set_string(Value &v, const std::string &s) {
  v.tag = TAG_OCTET_STRING;
  v.str = s;
  return true;
}

bool set_number(Value &v, uint8_t tag, int64_t n) {
  v.tag = tag;
  v.num = n;
  return true;
}

// A UPS reading, times `scale`, rounded. Unknown readings are left out of the MIB.
bool set_reading(Value &v, const Ctx &c, UpsValue which, uint8_t tag, float scale = 1.0f) {
  if (!c.ups.has(which))
    return false;
  float f = std::round(c.ups.get(which) * scale);
  if (tag != TAG_INTEGER && f < 0)
    f = 0;
  return set_number(v, tag, int64_t(f));
}

bool set_ups_string(Value &v, const std::string &s) { return !s.empty() && set_string(v, s); }

// upsBasicOutputStatus
int output_status(const UpsSnapshot &ups) {
  if (!ups.connected)
    return 1;  // unknown
  if (ups.on_battery())
    return ups.has(TEST_RESULT) && int(ups.get(TEST_RESULT)) == TEST_IN_PROGRESS ? 15 : 3;  // onBatteryTest / onBattery
  if (ups.flag(BOOST))
    return 4;  // onSmartBoost
  if (ups.flag(BUCK))
    return 12;  // onSmartTrim
  return 2;  // onLine
}

// upsBasicStateOutputState: 64 '0'/'1' flags, numbered from 1
std::string output_state(const UpsSnapshot &ups) {
  std::string flags(64, '0');
  auto set = [&flags](int n, bool on) {
    if (on)
      flags[n - 1] = '1';
  };
  const bool on_battery = ups.on_battery();
  set(1, ups.flag(OVERLOAD) || ups.flag(NEED_REPLACEMENT));  // Abnormal Condition Present
  set(2, on_battery);
  set(3, ups.low_battery());
  set(4, ups.connected && !on_battery);  // On Line
  set(5, ups.flag(NEED_REPLACEMENT));
  set(6, ups.connected);  // Serial Communication Established
  set(7, ups.flag(BOOST));
  set(8, ups.flag(BUCK));
  set(9, ups.flag(OVERLOAD));
  set(19, ups.connected);  // On
  set(29, ups.has(TEST_RESULT) && int(ups.get(TEST_RESULT)) == TEST_IN_PROGRESS);
  return flags;
}

const std::vector<Entry> &mib() {
  static const std::vector<Entry> ENTRIES = [] {
    std::vector<Entry> e;
    const Oid sys{1, 3, 6, 1, 2, 1, 1};           // SNMPv2-MIB system
    const Oid ups{1, 3, 6, 1, 4, 1, 318, 1, 1, 1};  // PowerNet-MIB upsObjects
    auto add = [&e](const Oid &base, std::initializer_list<uint32_t> tail, Getter get) {
      Oid oid = base;
      oid.insert(oid.end(), tail);
      e.push_back({std::move(oid), get});
    };

    add(sys, {1, 0}, [](const Ctx &c, Value &v) { return set_string(v, c.system.descr); });
    add(sys, {2, 0}, [](const Ctx &c, Value &v) {
      v.tag = TAG_OID;
      v.oid = OID_SYS_OBJECT_ID;
      return true;
    });
    add(sys, {3, 0}, [](const Ctx &c, Value &v) { return set_number(v, TAG_TIMETICKS, c.uptime); });
    add(sys, {4, 0}, [](const Ctx &c, Value &v) { return set_string(v, c.system.contact); });
    add(sys, {5, 0}, [](const Ctx &c, Value &v) { return set_string(v, c.system.name); });
    add(sys, {6, 0}, [](const Ctx &c, Value &v) { return set_string(v, c.system.location); });
    add(sys, {7, 0}, [](const Ctx &c, Value &v) { return set_number(v, TAG_INTEGER, 72); });

    // upsIdent
    add(ups, {1, 1, 1, 0}, [](const Ctx &c, Value &v) { return set_ups_string(v, c.ups.model); });
    add(ups, {1, 1, 2, 0}, [](const Ctx &c, Value &v) { return set_ups_string(v, c.ups.name); });
    add(ups, {1, 2, 1, 0}, [](const Ctx &c, Value &v) { return set_ups_string(v, c.ups.firmware); });
    add(ups, {1, 2, 3, 0}, [](const Ctx &c, Value &v) { return set_ups_string(v, c.ups.serial); });

    // upsBattery
    add(ups, {2, 1, 1, 0}, [](const Ctx &c, Value &v) {
      // unknown(1), batteryNormal(2), batteryLow(3)
      return set_number(v, TAG_INTEGER, !c.ups.connected ? 1 : c.ups.low_battery() ? 3 : 2);
    });
    add(ups, {2, 1, 2, 0}, [](const Ctx &c, Value &v) {
      return c.ups.connected && set_number(v, TAG_TIMETICKS, int64_t(c.ups.on_battery_seconds) * 100);
    });
    add(ups, {2, 1, 3, 0}, [](const Ctx &c, Value &v) {
      if (!c.ups.has(BATTERY_DATE) || c.ups.get(BATTERY_DATE) <= 0)
        return false;
      const uint32_t date = c.ups.get(BATTERY_DATE);
      char buf[16];
      snprintf(buf, sizeof(buf), "%02u/%02u/%02u", unsigned((date >> 5) & 0xF), unsigned(date & 0x1F),
               unsigned((1980 + (date >> 9)) % 100));
      return set_string(v, buf);
    });
    add(ups, {2, 2, 1, 0}, [](const Ctx &c, Value &v) { return set_reading(v, c, BATTERY_CHARGE, TAG_GAUGE32); });
    add(ups, {2, 2, 2, 0}, [](const Ctx &c, Value &v) { return set_reading(v, c, BATTERY_TEMPERATURE, TAG_GAUGE32); });
    add(ups, {2, 2, 3, 0},
        [](const Ctx &c, Value &v) { return set_reading(v, c, BATTERY_RUNTIME, TAG_TIMETICKS, 100.0f); });
    add(ups, {2, 2, 4, 0}, [](const Ctx &c, Value &v) {
      // noBatteryNeedsReplacing(1), batteryNeedsReplacing(2)
      return c.ups.connected && set_number(v, TAG_INTEGER, c.ups.flag(NEED_REPLACEMENT) ? 2 : 1);
    });
    add(ups, {2, 2, 7, 0},
        [](const Ctx &c, Value &v) { return set_reading(v, c, BATTERY_VOLTAGE_NOMINAL, TAG_INTEGER); });
    add(ups, {2, 2, 8, 0}, [](const Ctx &c, Value &v) { return set_reading(v, c, BATTERY_VOLTAGE, TAG_INTEGER); });
    // upsHighPrecBattery*: tenths
    add(ups, {2, 3, 1, 0},
        [](const Ctx &c, Value &v) { return set_reading(v, c, BATTERY_CHARGE, TAG_GAUGE32, 10.0f); });
    add(ups, {2, 3, 2, 0},
        [](const Ctx &c, Value &v) { return set_reading(v, c, BATTERY_TEMPERATURE, TAG_GAUGE32, 10.0f); });
    add(ups, {2, 3, 3, 0},
        [](const Ctx &c, Value &v) { return set_reading(v, c, BATTERY_VOLTAGE_NOMINAL, TAG_INTEGER, 10.0f); });
    add(ups, {2, 3, 4, 0},
        [](const Ctx &c, Value &v) { return set_reading(v, c, BATTERY_VOLTAGE, TAG_INTEGER, 10.0f); });

    // upsInput
    add(ups, {3, 2, 1, 0}, [](const Ctx &c, Value &v) { return set_reading(v, c, INPUT_VOLTAGE, TAG_GAUGE32); });
    add(ups, {3, 2, 4, 0}, [](const Ctx &c, Value &v) { return set_reading(v, c, INPUT_FREQUENCY, TAG_GAUGE32); });
    add(ups, {3, 3, 1, 0},
        [](const Ctx &c, Value &v) { return set_reading(v, c, INPUT_VOLTAGE, TAG_GAUGE32, 10.0f); });
    add(ups, {3, 3, 4, 0},
        [](const Ctx &c, Value &v) { return set_reading(v, c, INPUT_FREQUENCY, TAG_GAUGE32, 10.0f); });

    // upsOutput
    add(ups, {4, 1, 1, 0}, [](const Ctx &c, Value &v) { return set_number(v, TAG_INTEGER, output_status(c.ups)); });
    add(ups, {4, 2, 1, 0}, [](const Ctx &c, Value &v) { return set_reading(v, c, OUTPUT_VOLTAGE, TAG_GAUGE32); });
    add(ups, {4, 2, 2, 0}, [](const Ctx &c, Value &v) { return set_reading(v, c, OUTPUT_FREQUENCY, TAG_GAUGE32); });
    add(ups, {4, 2, 3, 0}, [](const Ctx &c, Value &v) { return set_reading(v, c, LOAD, TAG_GAUGE32); });
    add(ups, {4, 2, 4, 0}, [](const Ctx &c, Value &v) { return set_reading(v, c, OUTPUT_CURRENT, TAG_GAUGE32); });
    add(ups, {4, 3, 1, 0},
        [](const Ctx &c, Value &v) { return set_reading(v, c, OUTPUT_VOLTAGE, TAG_GAUGE32, 10.0f); });
    add(ups, {4, 3, 2, 0},
        [](const Ctx &c, Value &v) { return set_reading(v, c, OUTPUT_FREQUENCY, TAG_GAUGE32, 10.0f); });
    add(ups, {4, 3, 3, 0}, [](const Ctx &c, Value &v) { return set_reading(v, c, LOAD, TAG_GAUGE32, 10.0f); });
    add(ups, {4, 3, 4, 0},
        [](const Ctx &c, Value &v) { return set_reading(v, c, OUTPUT_CURRENT, TAG_GAUGE32, 10.0f); });

    // upsAdvConfig transfer points
    add(ups, {5, 2, 2, 0}, [](const Ctx &c, Value &v) { return set_reading(v, c, INPUT_TRANSFER_HIGH, TAG_INTEGER); });
    add(ups, {5, 2, 3, 0}, [](const Ctx &c, Value &v) { return set_reading(v, c, INPUT_TRANSFER_LOW, TAG_INTEGER); });

    // upsAdvTestDiagnosticsResults: ok(1), failed(2), invalidTest(3), testInProgress(4)
    add(ups, {7, 2, 3, 0}, [](const Ctx &c, Value &v) {
      if (!c.ups.has(TEST_RESULT))
        return false;
      switch (int(c.ups.get(TEST_RESULT))) {
        case TEST_PASSED:
          return set_number(v, TAG_INTEGER, 1);
        case TEST_WARNING:
        case TEST_ERROR:
          return set_number(v, TAG_INTEGER, 2);
        case TEST_ABORTED:
          return set_number(v, TAG_INTEGER, 3);
        case TEST_IN_PROGRESS:
          return set_number(v, TAG_INTEGER, 4);
        default:
          return false;
      }
    });

    // upsBasicStateOutputState
    add(ups, {11, 1, 1, 0}, [](const Ctx &c, Value &v) { return set_string(v, output_state(c.ups)); });

    std::sort(e.begin(), e.end(), [](const Entry &a, const Entry &b) { return a.oid < b.oid; });
    return e;
  }();
  return ENTRIES;
}

bool get_exact(const Ctx &ctx, const Oid &oid, Value &value) {
  const auto &entries = mib();
  auto it = std::lower_bound(entries.begin(), entries.end(), oid,
                             [](const Entry &e, const Oid &o) { return e.oid < o; });
  return it != entries.end() && it->oid == oid && it->get(ctx, value);
}

// The first object after `oid` that currently has a value
bool get_next(const Ctx &ctx, const Oid &oid, Oid &next, Value &value) {
  const auto &entries = mib();
  auto it = std::upper_bound(entries.begin(), entries.end(), oid,
                             [](const Oid &o, const Entry &e) { return o < e.oid; });
  for (; it != entries.end(); ++it) {
    value = Value{};
    if (it->get(ctx, value)) {
      next = it->oid;
      return true;
    }
  }
  return false;
}

Bytes build_response(int64_t version, const Ber &community, const Ber &request_id, int error, int index,
                     const Bytes &varbinds) {
  Bytes pdu;
  put_tlv(pdu, TAG_INTEGER, request_id.p, request_id.size());
  put_int(pdu, error);
  put_int(pdu, index);
  put_tlv(pdu, TAG_SEQUENCE, varbinds);

  Bytes msg;
  put_int(msg, version);
  put_tlv(msg, TAG_OCTET_STRING, community.p, community.size());
  put_tlv(msg, PDU_RESPONSE, pdu);

  Bytes out;
  put_tlv(out, TAG_SEQUENCE, msg);
  return out;
}

}  // namespace

std::vector<uint8_t> snmp_handle_request(const uint8_t *data, size_t len, const SnmpSystem &system,
                                         const UpsSnapshot &ups, uint32_t uptime_ticks) {
  Ber packet{data, data + len}, msg, ver, community, pdu, request_id, field1, field2, binds;
  uint8_t pdu_tag;
  if (!packet.expect(TAG_SEQUENCE, msg) || !msg.expect(TAG_INTEGER, ver) ||
      !msg.expect(TAG_OCTET_STRING, community) || !msg.next(pdu_tag, pdu))
    return {};
  const int64_t version = ber_int(ver);
  if (version != VERSION_1 && version != VERSION_2C)
    return {};
  if (community.size() != system.community.size() ||
      memcmp(community.p, system.community.data(), community.size()) != 0)
    return {};
  if (pdu_tag != PDU_GET && pdu_tag != PDU_GET_NEXT && pdu_tag != PDU_SET &&
      !(pdu_tag == PDU_GET_BULK && version == VERSION_2C))
    return {};
  if (!pdu.expect(TAG_INTEGER, request_id) || !pdu.expect(TAG_INTEGER, field1) || !pdu.expect(TAG_INTEGER, field2) ||
      !pdu.expect(TAG_SEQUENCE, binds))
    return {};

  // Requested OIDs; values in the request are ignored
  std::vector<Oid> oids;
  {
    Ber walk = binds;
    while (!walk.empty()) {
      Ber bind, name;
      if (!walk.expect(TAG_SEQUENCE, bind) || !bind.expect(TAG_OID, name) || oids.size() >= MAX_VARBINDS)
        return {};
      oids.emplace_back();
      if (!ber_oid(name, oids.back()))
        return {};
    }
  }

  const Ctx ctx{system, ups, uptime_ticks};
  const bool v1 = version == VERSION_1;
  // v1 errors send the request's varbinds back unchanged
  auto error = [&](int status, int index) {
    Bytes echo(binds.p, binds.end);
    return build_response(version, community, request_id, status, index, status == ERR_TOO_BIG ? Bytes{} : echo);
  };

  Bytes varbinds;
  if (pdu_tag == PDU_SET)
    return error(v1 ? ERR_NO_SUCH_NAME : ERR_NOT_WRITABLE, oids.empty() ? 0 : 1);

  if (pdu_tag == PDU_GET || pdu_tag == PDU_GET_NEXT) {
    for (size_t i = 0; i < oids.size(); i++) {
      Value value;
      Oid name = oids[i];
      bool found = pdu_tag == PDU_GET ? get_exact(ctx, oids[i], value) : get_next(ctx, oids[i], name, value);
      if (!found) {
        if (v1)
          return error(ERR_NO_SUCH_NAME, i + 1);
        value = Value{};
        value.tag = pdu_tag == PDU_GET ? NO_SUCH_OBJECT : END_OF_MIB_VIEW;
      }
      put_varbind(varbinds, name, value);
    }
    if (varbinds.size() > MAX_RESPONSE)
      return error(ERR_TOO_BIG, 0);
    return build_response(version, community, request_id, ERR_NONE, 0, varbinds);
  }

  // GetBulk (RFC 3416 4.2.3): the first non_repeaters OIDs once, the rest up to max_repetitions times
  const int64_t non_repeaters_raw = ber_int(field1);
  const int64_t max_repetitions_raw = ber_int(field2);
  const size_t non_repeaters = std::min<size_t>(non_repeaters_raw < 0 ? 0 : non_repeaters_raw, oids.size());
  const uint32_t max_repetitions =
      std::min<int64_t>(max_repetitions_raw < 0 ? 0 : max_repetitions_raw, MAX_REPETITIONS);

  auto add_next = [&](Oid &cursor) -> bool {
    Value value;
    Oid name;
    const bool found = get_next(ctx, cursor, name, value);
    if (!found) {
      value = Value{};
      value.tag = END_OF_MIB_VIEW;
      name = cursor;
    }
    Bytes bind;
    put_varbind(bind, name, value);
    if (varbinds.size() + bind.size() > MAX_RESPONSE)
      return false;
    varbinds.insert(varbinds.end(), bind.begin(), bind.end());
    cursor = name;
    return found;
  };

  bool full = false;
  for (size_t i = 0; i < non_repeaters && !full; i++) {
    Oid cursor = oids[i];
    const size_t before = varbinds.size();
    add_next(cursor);
    full = varbinds.size() == before;
  }
  std::vector<Oid> cursors(oids.begin() + non_repeaters, oids.end());
  for (uint32_t rep = 0; rep < max_repetitions && !full && !cursors.empty(); rep++) {
    bool any = false;
    for (auto &cursor : cursors) {
      const size_t before = varbinds.size();
      any = add_next(cursor) || any;
      if (varbinds.size() == before) {
        full = true;
        break;
      }
    }
    if (!any)
      break;  // every column hit the end of the MIB
  }
  return build_response(version, community, request_id, ERR_NONE, 0, varbinds);
}

std::vector<uint8_t> snmp_build_trap(const std::string &community, uint32_t agent_addr, uint32_t trap,
                                     const std::string &message, uint32_t uptime_ticks) {
  Bytes varbinds;
  Value text;
  text.tag = TAG_OCTET_STRING;
  text.str = message;
  put_varbind(varbinds, OID_MTRAPARGS_STRING, text);

  Bytes pdu;
  put_oid(pdu, OID_APC_ENTERPRISE);
  put_tlv(pdu, TAG_IP_ADDRESS, reinterpret_cast<const uint8_t *>(&agent_addr), 4);
  put_int(pdu, 6);  // enterpriseSpecific
  put_int(pdu, trap);
  put_int(pdu, uptime_ticks, TAG_TIMETICKS);
  put_tlv(pdu, TAG_SEQUENCE, varbinds);

  Bytes msg;
  put_int(msg, VERSION_1);
  put_tlv(msg, TAG_OCTET_STRING, reinterpret_cast<const uint8_t *>(community.data()), community.size());
  put_tlv(msg, PDU_TRAP_V1, pdu);

  Bytes out;
  put_tlv(out, TAG_SEQUENCE, msg);
  return out;
}

}  // namespace apc_ups
}  // namespace esphome
