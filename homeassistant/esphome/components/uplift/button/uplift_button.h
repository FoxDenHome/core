#pragma once

#include "esphome/core/component.h"
#include "esphome/components/button/button.h"
#include "../uplift.h"

namespace esphome {
namespace uplift {

class UpliftPresetButton : public esphome::button::Button, public esphome::Component, public esphome::Parented<Uplift> {
public:
    void dump_config() override;

    void set_preset(uint8_t preset) { this->preset = preset; }

protected:
    void press_action() override;

    uint8_t preset{0};
};

}
}
