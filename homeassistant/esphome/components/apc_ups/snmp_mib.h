#pragma once

// SNMP message handling for the agent: plain C++ (no ESPHome or IDF headers) so it can be
// tested on a PC with net-snmp's tools. The socket side lives in snmp_agent.cpp.

#include "ups_data.h"

#include <cstddef>
#include <cstdint>
#include <string>
#include <vector>

namespace esphome {
namespace apc_ups {

struct SnmpSystem {
  std::string community;
  std::string descr;
  std::string contact;
  std::string name;
  std::string location;
};

// APC PowerNet-MIB enterprise-specific trap numbers (sent as SNMPv1 traps, enterprise apc)
enum ApcTrap : uint32_t {
  TRAP_COMMUNICATION_LOST = 1,
  TRAP_OVERLOAD = 2,
  TRAP_DIAGNOSTICS_FAILED = 3,
  TRAP_ON_BATTERY = 5,
  TRAP_LOW_BATTERY = 7,
  TRAP_COMMUNICATION_ESTABLISHED = 8,
  TRAP_POWER_RESTORED = 9,
  TRAP_DIAGNOSTICS_PASSED = 10,
  TRAP_RETURN_FROM_LOW_BATTERY = 11,
};

// Answers one SNMPv1/v2c request (Get, GetNext, GetBulk; Set is refused). Returns an empty
// vector when there's nothing to send back (not SNMP, wrong community, ...).
std::vector<uint8_t> snmp_handle_request(const uint8_t *data, size_t len, const SnmpSystem &system,
                                         const UpsSnapshot &ups, uint32_t uptime_ticks);

// An SNMPv1 trap the way APC's network management cards send them: enterprise apc (318),
// the trap number as the specific trap, and the message in mtrapargsString.
// agent_addr is in network byte order.
std::vector<uint8_t> snmp_build_trap(const std::string &community, uint32_t agent_addr, uint32_t trap,
                                     const std::string &message, uint32_t uptime_ticks);

}  // namespace apc_ups
}  // namespace esphome
