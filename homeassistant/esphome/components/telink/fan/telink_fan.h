#pragma once

#include "esphome/core/component.h"
#include "esphome/components/fan/fan.h"
#include "../telink.h"

namespace esphome {
namespace telink {

class TelinkFan : public esphome::Component, public esphome::fan::Fan, public esphome::Parented<Telink> {
public:
    TelinkFan(int speed_count) : speed_count(speed_count) {}

    void setup() override;
    void dump_config() override;
    esphome::fan::FanTraits get_traits() override;

protected:
    void control(const esphome::fan::FanCall& call) override;
    void write_state();

    int speed_count;
};

}
}
