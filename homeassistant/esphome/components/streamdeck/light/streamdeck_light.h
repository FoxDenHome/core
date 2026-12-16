#pragma once

#include "esphome/components/light/light_output.h"
#include "esphome/components/light/light_state.h"
#include "../streamdeck.h"

#include <math.h>

namespace esphome {
namespace streamdeck {

class StreamDeckBacklight : public esphome::light::LightOutput, public esphome::Parented<StreamDeck> {
public:
    esphome::light::LightTraits get_traits() override {
        auto traits = esphome::light::LightTraits();
        traits.set_supported_color_modes({esphome::light::ColorMode::BRIGHTNESS});
        return traits;
    }

    void write_state(esphome::light::LightState* state) override {
        // Already 0 when the light is off
        float brightness;
        state->current_values_as_brightness(&brightness);
        this->parent_->set_brightness(static_cast<uint8_t>(lroundf(fminf(fmaxf(brightness, 0.0f), 1.0f) * 100.0f)));
    }
};

}
}
