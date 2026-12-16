#pragma once

// Dial geometry for gauge keys (see gauge.yaml). The face only has the ring and the ticks
// at either end of the scale; the band ticks depend on each gauge's thresholds, so they're
// lines placed at boot with the same mapping as the needle, and the space between them is
// tinted in each band's colour.

#include <algorithm>
#include <cmath>

#include "esphome/components/lvgl/lvgl_esphome.h"

namespace streamdeck_gauge {

// Matching icons/gauge_face.png and gauge_badge.png
static constexpr float CENTRE_X = 48;
static constexpr float CENTRE_Y = 47;
static constexpr float TICK_INNER = 32;
static constexpr float TICK_OUTER = 45;
static constexpr float NEEDLE = 30;
// The tint runs from the ticks' inner end out to the inside of the ring
static constexpr int32_t BAND_INNER = TICK_INNER;
static constexpr int32_t BAND_OUTER = 42;
// Degrees either side of straight up, clear of the badge
static constexpr float SWEEP = 105;

// Low, mid, high, above high
static constexpr uint32_t BAND_COLOURS[] = {0x0000FF, 0x00FF00, 0xFF8000, 0xFF0000};
// Text on a band-coloured background: whichever of black or white contrasts more
static constexpr uint32_t BAND_TEXT_COLOURS[] = {0xFFFFFF, 0x000000, 0x000000, 0x000000};
// Band tints, muted so what's drawn over them stands out. The dial's are thin arcs, so
// they need to be brighter than the history graph's full-height bands to show at all.
static constexpr lv_opa_t DIAL_BAND_OPA = LV_OPA_40;
static constexpr lv_opa_t GRAPH_BAND_OPA = LV_OPA_20;

// Logarithmic suits sensors whose bands span orders of magnitude (particulates), so the
// low bands still get room on the dial
enum class Scale { linear, log };

// How far along the dial a value sits, from 0 at the left end to 1 at the right. The scale
// starts at 0 and, like the last band, runs as far past high as mid is below it.
inline float fraction(float value, float mid, float high, Scale scale) {
    const float max = high + (high - mid);
    value = std::clamp(value, 0.0f, max);
    return scale == Scale::log ? log1pf(value) / log1pf(max) : value / max;
}

// Points line from inner to outer radius at that fraction of the dial. LVGL keeps the
// points pointer, so it must outlive the line.
inline void place(lv_obj_t *line, lv_point_precise_t *points, float fraction, float inner, float outer) {
    const float angle = (-SWEEP + fraction * 2 * SWEEP) * M_PI / 180.0f;
    // Whole pixels in this LVGL build
    points[0] = {lroundf(CENTRE_X + inner * sinf(angle)), lroundf(CENTRE_Y - inner * cosf(angle))};
    points[1] = {lroundf(CENTRE_X + outer * sinf(angle)), lroundf(CENTRE_Y - outer * cosf(angle))};
    lv_line_set_points(line, points, 2);
}

// Where each band starts and ends along the dial: 0, low, mid, high, 1
struct Bands {
    float edges[5];
};

inline void draw_bands(lv_event_t *event) {
    const Bands &bands = *static_cast<Bands *>(lv_event_get_user_data(event));
    lv_area_t area;
    lv_obj_get_coords(static_cast<lv_obj_t *>(lv_event_get_current_target(event)), &area);
    lv_draw_arc_dsc_t arc;
    lv_draw_arc_dsc_init(&arc);
    arc.center = {area.x1 + static_cast<int32_t>(CENTRE_X), area.y1 + static_cast<int32_t>(CENTRE_Y)};
    arc.radius = BAND_OUTER;
    arc.width = BAND_OUTER - BAND_INNER;
    arc.opa = DIAL_BAND_OPA;
    for (int band = 0; band < 4; band++) {
        // LVGL's angles run clockwise from 3 o'clock, so straight up is 270
        arc.start_angle = lroundf(270 - SWEEP + bands.edges[band] * 2 * SWEEP) % 360;
        arc.end_angle = lroundf(270 - SWEEP + bands.edges[band + 1] * 2 * SWEEP) % 360;
        arc.color = lv_color_hex(BAND_COLOURS[band]);
        lv_draw_arc(lv_event_get_layer(event), &arc);
    }
}

// Tints the bands on the key's face, under its ticks and needle
inline void add_bands(lv_obj_t *key, float low, float mid, float high, Scale scale) {
    auto *bands = new Bands{{0, fraction(low, mid, high, scale), fraction(mid, mid, high, scale),
                             fraction(high, mid, high, scale), 1}};
    lv_obj_add_event_cb(key, draw_bands, LV_EVENT_DRAW_MAIN, bands);
    lv_obj_invalidate(key);
}

}  // namespace streamdeck_gauge
