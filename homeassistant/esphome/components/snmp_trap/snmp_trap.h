#pragma once

#include "esphome/core/component.h"
#include "esphome/core/helpers.h"

#include <freertos/FreeRTOS.h>
#include <freertos/task.h>

#include <atomic>
#include <cstdint>
#include <deque>
#include <mutex>
#include <string>
#include <vector>

namespace esphome {
namespace snmp_trap {

struct Trap {
  std::string source;    // configured host name, or the address if sources are not restricted
  std::string address;   // sender IPv4
  std::string trap_oid;  // SNMPv2 style; v1 traps are converted per RFC 3584
  std::string values;    // varbinds as "oid=value; ..."
};

// Listens on UDP for SNMPv1 (Trap-PDU) and v2c (SNMPv2-Trap) messages. A task does the blocking socket and DNS
// work; traps are handed to the main loop, which fires on_trap.
class SnmpTrapReceiver : public Component {
 public:
  void setup() override;
  void loop() override;
  void dump_config() override;
  float get_setup_priority() const override { return setup_priority::AFTER_WIFI; }

  void set_port(uint16_t port) { this->port_ = port; }
  void set_community(const std::string &community) { this->community_ = community; }
  void add_source(const std::string &host) { this->sources_.push_back({host, 0}); }

  // (source, address, trap_oid, values)
  template<typename F> void add_on_trap_callback(F &&callback) { this->trap_callback_.add(std::forward<F>(callback)); }

 protected:
  struct Source {
    std::string host;
    uint32_t addr;  // network byte order, 0 = not resolved (yet)
  };

  static void task_(void *arg);
  void run_();
  void resolve_sources_();
  void handle_packet_(const uint8_t *data, size_t len, uint32_t from);

  uint16_t port_{162};
  std::string community_;
  std::mutex sources_lock_;  // addresses are written by the task, read by the task and dump_config
  std::vector<Source> sources_;
  uint32_t next_resolve_{0};

  TaskHandle_t task_handle_{nullptr};
  std::mutex queue_lock_;
  std::deque<Trap> queue_;
  std::atomic<uint32_t> dropped_{0};
  CallbackManager<void(std::string, std::string, std::string, std::string)> trap_callback_;
};

}  // namespace snmp_trap
}  // namespace esphome
