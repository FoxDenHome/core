#include "snmp_trap.h"

#include "esphome/core/hal.h"
#include "esphome/core/log.h"

#include <lwip/inet.h>
#include <lwip/netdb.h>
#include <lwip/sockets.h>

#include <algorithm>
#include <cstdio>
#include <cstring>

namespace esphome {
namespace snmp_trap {

static const char *const TAG = "snmp_trap";
static constexpr size_t MAX_PACKET = 1500;
static constexpr size_t MAX_QUEUE = 16;
static constexpr size_t MAX_VALUES = 1024;      // varbind text passed to on_trap
static constexpr size_t MAX_STRING = 96;        // per OCTET STRING value
static constexpr uint32_t RESOLVE_OK_MS = 300000;   // re-resolve sources (DHCP may move them)
static constexpr uint32_t RESOLVE_RETRY_MS = 10000;  // while some source doesn't resolve (e.g. no network yet)

static const char *const OID_SYS_UPTIME = "1.3.6.1.2.1.1.3.0";
static const char *const OID_SNMP_TRAP_OID = "1.3.6.1.6.3.1.1.4.1.0";

// BER tags
static constexpr uint8_t TAG_INTEGER = 0x02;
static constexpr uint8_t TAG_OCTET_STRING = 0x04;
static constexpr uint8_t TAG_NULL = 0x05;
static constexpr uint8_t TAG_OID = 0x06;
static constexpr uint8_t TAG_SEQUENCE = 0x30;
static constexpr uint8_t TAG_IP_ADDRESS = 0x40;
static constexpr uint8_t TAG_COUNTER32 = 0x41;
static constexpr uint8_t TAG_GAUGE32 = 0x42;
static constexpr uint8_t TAG_TIMETICKS = 0x43;
static constexpr uint8_t TAG_COUNTER64 = 0x46;
static constexpr uint8_t TAG_TRAP_V1 = 0xA4;
static constexpr uint8_t TAG_TRAP_V2 = 0xA7;

namespace {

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

uint64_t ber_uint(const Ber &v) {
  uint64_t out = 0;
  for (const uint8_t *q = v.p; q < v.end; q++)
    out = (out << 8) | *q;
  return out;
}

std::string ber_oid(const Ber &v) {
  std::string out;
  char buf[24];
  uint64_t arc = 0;
  bool first = true;
  for (const uint8_t *q = v.p; q < v.end; q++) {
    arc = (arc << 7) | (*q & 0x7F);
    if (*q & 0x80)
      continue;
    if (first) {
      // The first sub-identifier packs the first two arcs
      const unsigned top = arc < 40 ? 0 : arc < 80 ? 1 : 2;
      snprintf(buf, sizeof(buf), "%u.%llu", top, (unsigned long long) (arc - top * 40));
      first = false;
    } else {
      snprintf(buf, sizeof(buf), ".%llu", (unsigned long long) arc);
    }
    out += buf;
    arc = 0;
  }
  return out;
}

std::string ip_str(uint32_t addr) {
  const auto *b = reinterpret_cast<const uint8_t *>(&addr);
  char buf[16];
  snprintf(buf, sizeof(buf), "%u.%u.%u.%u", b[0], b[1], b[2], b[3]);
  return buf;
}

std::string ber_value(uint8_t tag, const Ber &v) {
  char buf[24];
  switch (tag) {
    case TAG_INTEGER:
      snprintf(buf, sizeof(buf), "%lld", (long long) ber_int(v));
      return buf;
    case TAG_COUNTER32:
    case TAG_GAUGE32:
    case TAG_TIMETICKS:
    case TAG_COUNTER64:
      snprintf(buf, sizeof(buf), "%llu", (unsigned long long) ber_uint(v));
      return buf;
    case TAG_OID:
      return ber_oid(v);
    case TAG_IP_ADDRESS: {
      uint32_t addr = 0;
      if (v.size() == 4)
        std::memcpy(&addr, v.p, 4);
      return ip_str(addr);
    }
    case TAG_OCTET_STRING: {
      const uint8_t *end = v.end;
      while (end > v.p && end[-1] == 0)
        end--;  // some agents NUL-terminate
      bool text = true;
      for (const uint8_t *q = v.p; q < end; q++)
        text = text && ((*q >= 0x20 && *q < 0x7F) || *q == '\t' || *q == '\r' || *q == '\n');
      if (text)
        return std::string(v.p, std::min(end, v.p + MAX_STRING));
      std::string out = "0x";
      for (const uint8_t *q = v.p; q < v.end && out.size() < MAX_STRING; q++) {
        snprintf(buf, sizeof(buf), "%02x", *q);
        out += buf;
      }
      return out;
    }
    case TAG_NULL:
    default:
      return "";
  }
}

}  // namespace

void SnmpTrapReceiver::setup() {
  if (xTaskCreate(&SnmpTrapReceiver::task_, "snmp_trap", 4096, this, 2, &this->task_handle_) != pdPASS) {
    ESP_LOGE(TAG, "Could not start the receiver task");
    this->mark_failed();
  }
}

void SnmpTrapReceiver::task_(void *arg) { static_cast<SnmpTrapReceiver *>(arg)->run_(); }

void SnmpTrapReceiver::run_() {
  std::vector<uint8_t> buf(MAX_PACKET);
  int fd = -1;
  for (;;) {
    if (fd < 0) {
      fd = lwip_socket(AF_INET, SOCK_DGRAM, IPPROTO_UDP);
      sockaddr_in addr{};
      addr.sin_family = AF_INET;
      addr.sin_port = htons(this->port_);
      addr.sin_addr.s_addr = htonl(INADDR_ANY);
      timeval tv{1, 0};  // wake up now and then to re-resolve sources
      if (fd < 0 || lwip_bind(fd, reinterpret_cast<sockaddr *>(&addr), sizeof(addr)) != 0 ||
          lwip_setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &tv, sizeof(tv)) != 0) {
        ESP_LOGW(TAG, "Could not listen on UDP port %u (errno %d), retrying", this->port_, errno);
        if (fd >= 0)
          lwip_close(fd);
        fd = -1;
        vTaskDelay(pdMS_TO_TICKS(5000));
        continue;
      }
    }

    if (!this->sources_.empty() && (int32_t) (millis() - this->next_resolve_) >= 0)
      this->resolve_sources_();

    sockaddr_in from{};
    socklen_t from_len = sizeof(from);
    const int n =
        lwip_recvfrom(fd, buf.data(), buf.size(), 0, reinterpret_cast<sockaddr *>(&from), &from_len);
    if (n > 0)
      this->handle_packet_(buf.data(), n, from.sin_addr.s_addr);
  }
}

void SnmpTrapReceiver::resolve_sources_() {
  bool all = true;
  // The list itself never changes after setup, so reading host outside the lock is fine.
  for (size_t i = 0; i < this->sources_.size(); i++) {
    const std::string &host = this->sources_[i].host;
    uint32_t addr = 0;
    in_addr parsed{};
    if (inet_aton(host.c_str(), &parsed)) {
      addr = parsed.s_addr;
    } else {
      addrinfo hints{};
      hints.ai_family = AF_INET;
      hints.ai_socktype = SOCK_DGRAM;
      addrinfo *res = nullptr;
      if (lwip_getaddrinfo(host.c_str(), nullptr, &hints, &res) == 0 && res != nullptr) {
        addr = reinterpret_cast<sockaddr_in *>(res->ai_addr)->sin_addr.s_addr;
        lwip_freeaddrinfo(res);
      }
    }
    std::lock_guard<std::mutex> guard(this->sources_lock_);
    Source &src = this->sources_[i];
    if (addr == 0) {
      all = false;
      if (src.addr == 0) {
        ESP_LOGD(TAG, "Could not resolve %s yet", host.c_str());
      }
      // else keep the last known address
    } else if (addr != src.addr) {
      ESP_LOGI(TAG, "Source %s is %s", host.c_str(), ip_str(addr).c_str());
      src.addr = addr;
    }
  }
  this->next_resolve_ = millis() + (all ? RESOLVE_OK_MS : RESOLVE_RETRY_MS);
}

void SnmpTrapReceiver::handle_packet_(const uint8_t *data, size_t len, uint32_t from) {
  Trap trap;
  trap.address = ip_str(from);
  if (this->sources_.empty()) {
    trap.source = trap.address;
  } else {
    std::lock_guard<std::mutex> guard(this->sources_lock_);
    for (const auto &src : this->sources_) {
      if (src.addr == from) {
        trap.source = src.host;
        break;
      }
    }
  }
  if (trap.source.empty()) {
    ESP_LOGD(TAG, "Ignoring packet from %s: not a configured source", trap.address.c_str());
    return;
  }

  Ber packet{data, data + len}, msg, ver, community, pdu, binds;
  uint8_t pdu_tag;
  if (!packet.expect(TAG_SEQUENCE, msg) || !msg.expect(TAG_INTEGER, ver) ||
      !msg.expect(TAG_OCTET_STRING, community) || !msg.next(pdu_tag, pdu)) {
    ESP_LOGD(TAG, "Ignoring malformed packet from %s", trap.address.c_str());
    return;
  }
  if (!this->community_.empty() &&
      std::string(community.p, community.end) != this->community_) {
    ESP_LOGW(TAG, "Ignoring trap from %s: wrong community", trap.address.c_str());
    return;
  }

  const int64_t version = ber_int(ver);
  if (version == 0 && pdu_tag == TAG_TRAP_V1) {
    Ber enterprise, agent, generic, specific, stamp;
    if (!pdu.expect(TAG_OID, enterprise) || !pdu.expect(TAG_IP_ADDRESS, agent) ||
        !pdu.expect(TAG_INTEGER, generic) || !pdu.expect(TAG_INTEGER, specific) ||
        !pdu.expect(TAG_TIMETICKS, stamp) || !pdu.expect(TAG_SEQUENCE, binds)) {
      ESP_LOGD(TAG, "Ignoring malformed v1 trap from %s", trap.address.c_str());
      return;
    }
    // RFC 3584 3.1: generic traps map to snmpTraps.N, enterprise-specific ones to enterprise.0.specific
    char buf[24];
    const int64_t gen = ber_int(generic);
    if (gen >= 0 && gen < 6) {
      snprintf(buf, sizeof(buf), "1.3.6.1.6.3.1.1.5.%d", (int) gen + 1);
      trap.trap_oid = buf;
    } else {
      snprintf(buf, sizeof(buf), ".0.%lld", (long long) ber_int(specific));
      trap.trap_oid = ber_oid(enterprise) + buf;
    }
  } else if (version == 1 && pdu_tag == TAG_TRAP_V2) {
    Ber request_id, error_status, error_index;
    if (!pdu.expect(TAG_INTEGER, request_id) || !pdu.expect(TAG_INTEGER, error_status) ||
        !pdu.expect(TAG_INTEGER, error_index) || !pdu.expect(TAG_SEQUENCE, binds)) {
      ESP_LOGD(TAG, "Ignoring malformed v2c trap from %s", trap.address.c_str());
      return;
    }
  } else {
    ESP_LOGD(TAG, "Ignoring SNMP message from %s: version %lld, PDU 0x%02X", trap.address.c_str(),
             (long long) version, pdu_tag);
    return;
  }

  while (!binds.empty()) {
    Ber bind, name, value;
    uint8_t tag;
    if (!binds.expect(TAG_SEQUENCE, bind) || !bind.expect(TAG_OID, name) || !bind.next(tag, value))
      break;
    const std::string oid = ber_oid(name);
    if (oid == OID_SYS_UPTIME)
      continue;
    if (oid == OID_SNMP_TRAP_OID && tag == TAG_OID) {
      trap.trap_oid = ber_oid(value);
      continue;
    }
    if (trap.values.size() >= MAX_VALUES)
      continue;
    if (!trap.values.empty())
      trap.values += "; ";
    trap.values += oid + "=" + ber_value(tag, value);
  }
  if (trap.values.size() > MAX_VALUES)
    trap.values.resize(MAX_VALUES);
  if (trap.trap_oid.empty()) {
    ESP_LOGD(TAG, "Ignoring v2c trap from %s without snmpTrapOID", trap.address.c_str());
    return;
  }

  std::lock_guard<std::mutex> guard(this->queue_lock_);
  if (this->queue_.size() >= MAX_QUEUE) {
    this->dropped_++;
    return;
  }
  this->queue_.push_back(std::move(trap));
}

void SnmpTrapReceiver::loop() {
  std::deque<Trap> traps;
  {
    std::lock_guard<std::mutex> guard(this->queue_lock_);
    traps.swap(this->queue_);
  }
  for (auto &trap : traps) {
    ESP_LOGI(TAG, "Trap from %s (%s): %s %s", trap.source.c_str(), trap.address.c_str(), trap.trap_oid.c_str(),
             trap.values.c_str());
    this->trap_callback_.call(trap.source, trap.address, trap.trap_oid, trap.values);
  }
  const uint32_t dropped = this->dropped_.exchange(0);
  if (dropped)
    ESP_LOGW(TAG, "Dropped %u traps: queue full", (unsigned) dropped);
}

void SnmpTrapReceiver::dump_config() {
  ESP_LOGCONFIG(TAG, "SNMP trap receiver:");
  ESP_LOGCONFIG(TAG, "  Port: %u", this->port_);
  ESP_LOGCONFIG(TAG, "  Community: %s", this->community_.empty() ? "(any)" : "(set)");
  if (this->sources_.empty()) {
    ESP_LOGCONFIG(TAG, "  Sources: (any)");
    return;
  }
  std::lock_guard<std::mutex> guard(this->sources_lock_);
  for (const auto &src : this->sources_)
    ESP_LOGCONFIG(TAG, "  Source: %s (%s)", src.host.c_str(), src.addr ? ip_str(src.addr).c_str() : "unresolved");
}

}  // namespace snmp_trap
}  // namespace esphome
