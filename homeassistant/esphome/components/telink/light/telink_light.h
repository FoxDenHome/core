#pragma once

#include "esphome/components/light/light_output.h"
#include "esphome/components/light/light_state.h"
#include "../telink.h"

namespace esphome {
namespace telink {

class TelinkRGBLight : public esphome::light::LightOutput, public esphome::Parented<Telink> {
public:
    esphome::light::LightTraits get_traits() override {
        auto traits = esphome::light::LightTraits();
        traits.set_supported_color_modes({esphome::light::ColorMode::RGB});
        return traits;
    }

    void write_state(esphome::light::LightState* state) override {
        float red, green, blue;
        state->current_values_as_rgb(&red, &green, &blue);
        this->parent_->set_rgb(float_to_level(red), float_to_level(green), float_to_level(blue));
    }
};

class TelinkLaserLight : public esphome::light::LightOutput, public esphome::Parented<Telink> {
public:
    esphome::light::LightTraits get_traits() override {
        auto traits = esphome::light::LightTraits();
        traits.set_supported_color_modes({esphome::light::ColorMode::BRIGHTNESS});
        return traits;
    }

    void write_state(esphome::light::LightState* state) override {
        float brightness;
        state->current_values_as_brightness(&brightness);
        this->parent_->set_laser(float_to_level(brightness));
    }
};

}
}
