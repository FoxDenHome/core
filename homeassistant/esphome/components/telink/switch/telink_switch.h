#pragma once

#include "esphome/core/component.h"
#include "esphome/components/switch/switch.h"
#include "../telink.h"

namespace esphome {
namespace telink {

class TelinkBreatheSwitch : public esphome::switch_::Switch, public esphome::Component, public esphome::Parented<Telink> {
public:
    void setup() override;
    void dump_config() override;

protected:
    void write_state(bool state) override;
};

}
}
