#pragma once

// The RGB, HSV and temperature modes on a light's page (see light.yaml): what each step
// key sends to Home Assistant, and the colour it previews. Every row is a container whose
// children are its keys, in order.

#include <algorithm>
#include <cstdio>
#include <string>

#include "esphome/components/lvgl/lvgl_esphome.h"

namespace streamdeck_light {

struct Rgb {
    int r, g, b;
};

struct Hs {
    float h, s;
};

// The labels in light.yaml match these
static constexpr int CHANNEL_STEPS[8] = {0, 36, 73, 109, 146, 182, 219, 255};
static constexpr int HUE_STEPS[8] = {0, 45, 90, 135, 180, 225, 270, 315};
static constexpr int SATURATION_STEPS[8] = {0, 14, 29, 43, 57, 71, 86, 100};
static constexpr int BRIGHTNESS_PCT_STEPS[8] = {13, 25, 38, 50, 63, 75, 88, 100};
// Two rows across what Hue bulbs do; HA clamps it to each light's own range
static constexpr int KELVIN_STEPS[16] = {2000, 2300, 2600, 2900, 3200, 3500, 3800, 4100,
                                         4400, 4700, 5000, 5300, 5600, 5900, 6200, 6500};
// HA's color_temperature_to_rgb of KELVIN_STEPS
static constexpr Rgb KELVIN_RGB[16] = {
    {255, 136, 13},  {255, 150, 50},  {255, 162, 79},  {255, 173, 102}, {255, 183, 123}, {255, 192, 140},
    {255, 200, 156}, {255, 208, 170}, {255, 215, 183}, {255, 221, 195}, {255, 228, 205}, {255, 233, 215},
    {255, 239, 225}, {255, 244, 234}, {255, 249, 242}, {255, 254, 250},
};

// rgb_color: "(255, 128, 0)", or "None" while off, which shows as white
inline Rgb parse_rgb(const std::string &state) {
    Rgb c{};
    if (sscanf(state.c_str(), "%*c%d, %d, %d", &c.r, &c.g, &c.b) != 3) {
        return {255, 255, 255};
    }
    return c;
}

// hs_color: "(30.0, 50.0)", or "None" while off, which shows as fully saturated red so
// the hue keys still show their colours
inline Hs parse_hs(const std::string &state) {
    Hs hs{};
    if (sscanf(state.c_str(), "%*c%f, %f", &hs.h, &hs.s) != 2) {
        return {0, 100};
    }
    return hs;
}

// Dim lights still get a bit of colour, so 1% doesn't look the same as off
inline lv_color_t shade(Rgb c, float brightness) {
    const float f = brightness / 255.0f * 0.8f + 0.2f;
    return lv_color_make(c.r * f, c.g * f, c.b * f);
}

// HA keeps the brightest channel at 255 and handles brightness on its own, so a channel
// sets the mix rather than a level: (255, 128, 0) with red at 128 comes out as (255, 255, 0)
inline Rgb with_channel(Rgb c, int channel, int step) {
    int v[3] = {c.r, c.g, c.b};
    v[channel] = CHANNEL_STEPS[step];
    const int top = std::max({v[0], v[1], v[2]});
    // All three off isn't a colour, so that key leaves it alone
    if (top == 0) {
        return c;
    }
    return {v[0] * 255 / top, v[1] * 255 / top, v[2] * 255 / top};
}

inline Rgb from_hs(float h, float s) {
    const lv_color_t c = lv_color_hsv_to_rgb(h, s, 100);
    return {c.red, c.green, c.blue};
}

// light.turn_on data. It goes out as data_template, so HA turns the lists into lists.
inline std::string rgb_data(const std::string &rgb, int channel, int step) {
    const Rgb c = with_channel(parse_rgb(rgb), channel, step);
    return esphome::str_sprintf("[%d, %d, %d]", c.r, c.g, c.b);
}

inline std::string hue_data(const std::string &hs, int step) {
    return esphome::str_sprintf("[%d, %.0f]", HUE_STEPS[step], parse_hs(hs).s);
}

inline std::string saturation_data(const std::string &hs, int step) {
    return esphome::str_sprintf("[%.0f, %d]", parse_hs(hs).h, SATURATION_STEPS[step]);
}

template<typename F> void paint(lv_obj_t *row, F colour_of) {
    for (uint32_t i = 0; i < lv_obj_get_child_count(row); i++) {
        lv_obj_set_style_bg_color(lv_obj_get_child(row, i), colour_of(i), LV_PART_MAIN);
    }
}

}  // namespace streamdeck_light
