#pragma once

#include "esphome/core/defines.h"
#ifdef USE_LVGL

#include "esphome/core/component.h"
#include "esphome/core/helpers.h"
#include "esphome/components/lvgl/lvgl_esphome.h"
#include "streamdeck.h"

namespace esphome {
namespace streamdeck {

// Feeds held keys to LVGL as touches in the middle of each key. An LVGL pointer only
// tracks one point, so this has a few of them, like fingers: a newly held key takes a
// free one and keeps it until let go. That way keys held together each get their own
// press, click and long press.
class StreamDeckLvglInput : public esphome::Component, public esphome::Parented<StreamDeck> {
public:
    static constexpr size_t POINTERS = 4;

    StreamDeckLvglInput(esphome::lvgl::LvglComponent* lvgl, uint16_t long_press_time, uint16_t long_press_repeat_time)
        : lvgl(lvgl), long_press_time(long_press_time), long_press_repeat_time(long_press_repeat_time) {}

    void setup() override;
    void loop() override;
    // After LVGL has its display
    float get_setup_priority() const override { return esphome::setup_priority::LATE; }

protected:
    struct Pointer {
        StreamDeckLvglInput* parent{};
        lv_indev_t* indev{};
        // Held key, or -1
        int8_t key{-1};
        // Let go, but LVGL hasn't read that yet, so it can't take a new key without
        // LVGL seeing the touch jump straight to it
        bool releasing{false};
    };

    static void read(lv_indev_t* indev, lv_indev_data_t* data);

    esphome::lvgl::LvglComponent* lvgl;
    uint16_t long_press_time;
    uint16_t long_press_repeat_time;
    Pointer pointers[POINTERS]{};
    uint32_t last_keys{0};
};

}
}

#endif
