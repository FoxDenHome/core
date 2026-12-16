#include "snmp_agent.h"

#include "esphome/core/application.h"
#include "esphome/core/hal.h"
#include "esphome/core/log.h"
#include "esphome/core/version.h"

#include <esp_timer.h>
#include <lwip/inet.h>
#include <lwip/netdb.h>
#include <lwip/sockets.h>

#include <cstdio>

namespace esphome {
namespace apc_ups {

static const char *const TAG = "apc_ups.snmp";
static constexpr size_t MAX_PACKET = 1500;
static constexpr size_t MAX_TRAPS = 16;
static constexpr uint32_t RESOLVE_OK_MS = 300000;    // re-resolve targets (DHCP may move them)
static constexpr uint32_t RESOLVE_RETRY_MS = 10000;  // while some target doesn't resolve

static std::string ip_str(uint32_t addr) {
  const auto *b = reinterpret_cast<const uint8_t *>(&addr);
  char buf[16];
  snprintf(buf, sizeof(buf), "%u.%u.%u.%u", b[0], b[1], b[2], b[3]);
  return buf;
}

// sysUpTime and trap timestamps, in hundredths of a second
static uint32_t uptime_ticks() { return uint32_t(esp_timer_get_time() / 10000); }

void SnmpAgent::setup() {
  {
    std::lock_guard<std::mutex> guard(this->lock_);
    this->system_.name = App.get_name();
    this->system_.descr = "APC UPS on USB, ESPHome " ESPHOME_VERSION " SNMP bridge";
  }
  if (xTaskCreate(&SnmpAgent::task_, "snmp_agent", 6144, this, 2, &this->task_handle_) != pdPASS) {
    ESP_LOGE(TAG, "Could not start the agent task");
    this->mark_failed();
  }
}

void SnmpAgent::update(const UpsSnapshot &snapshot) {
  std::lock_guard<std::mutex> guard(this->lock_);
  this->snapshot_ = snapshot;
  // sysDescr reads like the cards' (which name the UPS model) so a person walking it knows what it is
  std::string descr = "APC UPS on USB, ESPHome " ESPHOME_VERSION " SNMP bridge";
  if (!snapshot.model.empty())
    descr += " (" + snapshot.model + (snapshot.serial.empty() ? "" : " SN " + snapshot.serial) + ")";
  this->system_.descr = descr;
}

void SnmpAgent::send_trap(uint32_t trap, const std::string &message) {
  if (this->targets_.empty())
    return;
  std::lock_guard<std::mutex> guard(this->lock_);
  if (this->traps_.size() >= MAX_TRAPS) {
    ESP_LOGW(TAG, "Trap queue full, dropping trap %u", (unsigned) trap);
    return;
  }
  this->traps_.push_back({trap, message});
}

void SnmpAgent::task_(void *arg) { static_cast<SnmpAgent *>(arg)->run_(); }

void SnmpAgent::run_() {
  std::vector<uint8_t> buf(MAX_PACKET);
  int fd = -1;
  for (;;) {
    if (fd < 0) {
      fd = lwip_socket(AF_INET, SOCK_DGRAM, IPPROTO_UDP);
      sockaddr_in addr{};
      addr.sin_family = AF_INET;
      addr.sin_port = htons(this->port_);
      addr.sin_addr.s_addr = htonl(INADDR_ANY);
      // Short timeout so queued traps go out promptly
      timeval tv{0, 200000};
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

    if (!this->targets_.empty() && (int32_t) (millis() - this->next_resolve_) >= 0)
      this->resolve_targets_();
    this->send_traps_(fd);

    sockaddr_in from{};
    socklen_t from_len = sizeof(from);
    const int n = lwip_recvfrom(fd, buf.data(), buf.size(), 0, reinterpret_cast<sockaddr *>(&from), &from_len);
    if (n <= 0)
      continue;

    std::vector<uint8_t> response;
    {
      std::lock_guard<std::mutex> guard(this->lock_);
      response = snmp_handle_request(buf.data(), n, this->system_, this->snapshot_, uptime_ticks());
    }
    if (response.empty()) {
      ESP_LOGV(TAG, "No response to %d bytes from %s", n, ip_str(from.sin_addr.s_addr).c_str());
      continue;
    }
    lwip_sendto(fd, response.data(), response.size(), 0, reinterpret_cast<sockaddr *>(&from), from_len);
  }
}

void SnmpAgent::resolve_targets_() {
  bool all = true;
  for (auto &target : this->targets_) {
    uint32_t addr = 0;
    in_addr parsed{};
    if (inet_aton(target.host.c_str(), &parsed)) {
      addr = parsed.s_addr;
    } else {
      addrinfo hints{};
      hints.ai_family = AF_INET;
      hints.ai_socktype = SOCK_DGRAM;
      addrinfo *res = nullptr;
      if (lwip_getaddrinfo(target.host.c_str(), nullptr, &hints, &res) == 0 && res != nullptr) {
        addr = reinterpret_cast<sockaddr_in *>(res->ai_addr)->sin_addr.s_addr;
        lwip_freeaddrinfo(res);
      }
    }
    if (addr == 0) {
      all = false;
      if (target.addr == 0) {
        ESP_LOGD(TAG, "Could not resolve trap target %s yet", target.host.c_str());
      }
      // else keep the last known address
    } else if (addr != target.addr) {
      ESP_LOGI(TAG, "Trap target %s is %s", target.host.c_str(), ip_str(addr).c_str());
      target.addr = addr;
    }
  }
  this->next_resolve_ = millis() + (all ? RESOLVE_OK_MS : RESOLVE_RETRY_MS);
}

void SnmpAgent::send_traps_(int fd) {
  std::deque<PendingTrap> traps;
  {
    std::lock_guard<std::mutex> guard(this->lock_);
    traps.swap(this->traps_);
  }
  for (const auto &trap : traps) {
    for (const auto &target : this->targets_) {
      if (target.addr == 0) {
        ESP_LOGW(TAG, "Trap %u not sent to %s: not resolved", (unsigned) trap.trap, target.host.c_str());
        continue;
      }
      sockaddr_in to{};
      to.sin_family = AF_INET;
      to.sin_port = htons(target.port);
      to.sin_addr.s_addr = target.addr;

      // The trap names the address we reach the target from
      uint32_t agent_addr = 0;
      int probe = lwip_socket(AF_INET, SOCK_DGRAM, IPPROTO_UDP);
      if (probe >= 0) {
        sockaddr_in local{};
        socklen_t local_len = sizeof(local);
        if (lwip_connect(probe, reinterpret_cast<sockaddr *>(&to), sizeof(to)) == 0 &&
            lwip_getsockname(probe, reinterpret_cast<sockaddr *>(&local), &local_len) == 0)
          agent_addr = local.sin_addr.s_addr;
        lwip_close(probe);
      }

      const auto packet = snmp_build_trap(this->trap_community_, agent_addr, trap.trap, trap.message, uptime_ticks());
      if (lwip_sendto(fd, packet.data(), packet.size(), 0, reinterpret_cast<sockaddr *>(&to), sizeof(to)) < 0) {
        ESP_LOGW(TAG, "Sending trap %u to %s failed (errno %d)", (unsigned) trap.trap, target.host.c_str(), errno);
      } else {
        ESP_LOGI(TAG, "Sent trap %u to %s: %s", (unsigned) trap.trap, target.host.c_str(), trap.message.c_str());
      }
    }
  }
}

void SnmpAgent::dump_config() {
  ESP_LOGCONFIG(TAG, "SNMP agent:");
  ESP_LOGCONFIG(TAG, "  Port: %u", this->port_);
  for (const auto &target : this->targets_)
    ESP_LOGCONFIG(TAG, "  Trap target: %s:%u (%s)", target.host.c_str(), target.port,
                  target.addr ? ip_str(target.addr).c_str() : "unresolved");
}

}  // namespace apc_ups
}  // namespace esphome
