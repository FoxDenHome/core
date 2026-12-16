#include "telink_switch.h"
#include "esphome/core/log.h"

namespace esphome {
namespace telink {

static const char* const TAG = "telink.switch";

void TelinkBreatheSwitch::setup() {
    this->write_state(this->get_initial_state_with_restore_mode().value_or(false));
}

void TelinkBreatheSwitch::dump_config() {
    LOG_SWITCH("", "Telink Breathe Switch", this);
}

void TelinkBreatheSwitch::write_state(bool state) {
    this->parent_->set_breathe(state);
    this->publish_state(state);
}

}
}
