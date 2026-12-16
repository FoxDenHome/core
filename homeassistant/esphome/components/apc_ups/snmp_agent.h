#pragma once

#include "esphome/core/component.h"
#include "esphome/core/helpers.h"

#include "snmp_mib.h"
#include "ups_data.h"

#include <freertos/FreeRTOS.h>
#include <freertos/task.h>

#include <deque>
#include <mutex>
#include <string>
#include <vector>

namespace esphome {
namespace apc_ups {

// Answers SNMP requests the way an APC Network Management Card does (SNMPv2-MIB system
// group plus PowerNet-MIB's ups objects), so tooling written for those cards works
// unchanged, and sends the cards' SNMPv1 traps. A task owns the socket and does DNS.
class SnmpAgent : public Component {
 public:
  void setup() override;
  void dump_config() override;
  float get_setup_priority() const override { return setup_priority::AFTER_CONNECTION; }

  void set_port(uint16_t port) { this->port_ = port; }
  void set_community(const std::string &community) { this->system_.community = community; }
  void set_contact(const std::string &contact) { this->system_.contact = contact; }
  void set_location(const std::string &location) { this->system_.location = location; }
  void set_trap_community(const std::string &community) { this->trap_community_ = community; }
  void add_trap_target(const std::string &host, uint16_t port) { this->targets_.push_back({host, port, 0}); }

  // Called from the main loop whenever the UPS readings change
  void update(const UpsSnapshot &snapshot);
  void send_trap(uint32_t trap, const std::string &message);

 protected:
  struct Target {
    std::string host;
    uint16_t port;
    uint32_t addr;  // network byte order, 0 = not resolved (yet)
  };
  struct PendingTrap {
    uint32_t trap;
    std::string message;
  };

  static void task_(void *arg);
  void run_();
  void resolve_targets_();
  void send_traps_(int fd);

  uint16_t port_{161};
  std::string trap_community_{"public"};
  std::vector<Target> targets_;  // only touched by the task after setup
  uint32_t next_resolve_{0};

  // Shared with the task
  std::mutex lock_;
  SnmpSystem system_;
  UpsSnapshot snapshot_;
  std::deque<PendingTrap> traps_;

  TaskHandle_t task_handle_{nullptr};
};

}  // namespace apc_ups
}  // namespace esphome
