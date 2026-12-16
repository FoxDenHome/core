#include "telink_fan.h"
#include "esphome/core/log.h"

namespace esphome {
namespace telink {

static const char* const TAG = "telink.fan";

void TelinkFan::setup() {
    auto restore = this->restore_state_();
    if (restore.has_value()) {
        restore->apply(*this);
    }
    this->write_state();
}

void TelinkFan::dump_config() {
    LOG_FAN("", "Telink Fan", this);
}

esphome::fan::FanTraits TelinkFan::get_traits() {
    return esphome::fan::FanTraits(false, true, false, this->speed_count);
}

void TelinkFan::control(const esphome::fan::FanCall& call) {
    auto call_state = call.get_state();
    if (call_state.has_value()) {
        this->state = *call_state;
    }
    auto call_speed = call.get_speed();
    if (call_speed.has_value()) {
        this->speed = *call_speed;
    }

    this->write_state();
    this->publish_state();
}

void TelinkFan::write_state() {
    const float level = this->state ? static_cast<float>(this->speed) / static_cast<float>(this->speed_count) : 0.0f;
    this->parent_->set_motor(float_to_level(level));
}

}
}
