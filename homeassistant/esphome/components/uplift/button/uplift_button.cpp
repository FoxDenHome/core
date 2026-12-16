#include "uplift_button.h"
#include "esphome/core/log.h"

namespace esphome {
namespace uplift {

static const char* const TAG = "uplift.button";

void UpliftPresetButton::dump_config() {
    LOG_BUTTON("", "Uplift Preset Button", this);
    ESP_LOGCONFIG(TAG, "  Preset: %u", this->preset);
}

void UpliftPresetButton::press_action() {
    this->parent_->press_preset(this->preset);
}

}
}
