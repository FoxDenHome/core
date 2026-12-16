#pragma once

// History graph for a gauge's page (see gauge.yaml). The graph spans the right 7 columns
// at 30 minutes per key, with "now" at the right edge. Older points come from HA's
// 5-minute statistics, fetched each time the page opens; everything since boot comes from
// the deck's own samples, which are finer and include the last few minutes HA hasn't
// compiled yet. The Y axis is drawn as labels at the middle of each left column key,
// since the key bezels would hide gridlines on the row boundaries. It's linear or log to
// match the gauge's dial.

#include <cmath>
#include <map>
#include <string>
#include <vector>

#include "esphome/components/lvgl/lvgl_esphome.h"
#include "esphome/core/hal.h"

#include "gauge.h"

namespace streamdeck_history {

static constexpr uint32_t MS_PER_KEY = 30 * 60 * 1000;
static constexpr int KEY_SIZE = 96;
static constexpr int GRAPH_KEYS = 7;
static constexpr uint32_t WINDOW_MS = MS_PER_KEY * GRAPH_KEYS;
// One sample per pixel is plenty: a key's 30 minutes over 96 px is ~19 s each
static constexpr uint32_t SAMPLE_MS = MS_PER_KEY / KEY_SIZE;
static constexpr size_t SAMPLES = WINDOW_MS / SAMPLE_MS + 2;
// Longer gaps than this (HA down, sensor unavailable) leave a break in the line
static constexpr uint32_t GAP_MS = 11 * 60 * 1000;
static constexpr int ROWS = 4;
// A log axis can't show 0, so readings below this sit on it
static constexpr float LOG_FLOOR = 1;

static constexpr uint32_t GRID_COLOUR = 0x808080;
// The line takes the colour of the band it's in, at full brightness (pure blue is too
// dark against its own tint, so it's lightened)
static constexpr uint32_t LINE_COLOURS[] = {0x4D7DFF, 0x00FF00, 0xFF8000, 0xFF0000};

struct Point {
    uint32_t ms;
    float value;
};

struct History {
    float bounds[3]{};  // low, mid, high
    streamdeck_gauge::Scale scale{};
    // Ring buffer of the deck's own samples, oldest at head
    Point samples[SAMPLES]{};
    size_t head{};
    size_t count{};
    uint32_t sample_start{};
    std::vector<Point> stats;

    lv_obj_t *graph{};
    lv_obj_t *axis[ROWS]{};
    // Axis position (the value, or its log10) at the bottom edge and per pixel, worked out
    // before drawing
    float bottom{};
    float per_pixel{1};

    const Point &sample(size_t i) const { return this->samples[(this->head + i) % SAMPLES]; }
};

inline float axis_of(const History &h, float value) {
    return h.scale == streamdeck_gauge::Scale::log ? log10f(std::max(value, LOG_FLOOR)) : value;
}

inline int band_of(const History &h, float value) {
    int band = 0;
    while (band < 3 && value > h.bounds[band]) {
        band++;
    }
    return band;
}

// Calls f(point) for every point in the window, oldest first: statistics until the deck's
// own samples start, then those
template<typename F> inline void for_each_point(const History &h, uint32_t now, F f) {
    const uint32_t first_sample = h.count > 0 ? h.sample(0).ms : now;
    for (const Point &p : h.stats) {
        if (now - p.ms <= WINDOW_MS + GAP_MS && now - p.ms > now - first_sample) {
            f(p);
        }
    }
    for (size_t i = 0; i < h.count; i++) {
        const Point &p = h.sample(i);
        if (now - p.ms <= WINDOW_MS + GAP_MS) {
            f(p);
        }
    }
}

inline float nice_step(float raw) {
    const float magnitude = powf(10, floorf(log10f(raw)));
    for (float m : {1.0f, 2.0f, 5.0f, 10.0f}) {
        if (m * magnitude >= raw) {
            return m * magnitude;
        }
    }
    return 10 * magnitude;
}

// Largest 1, 2 or 5 times a power of ten that's at most x
inline float nice_floor(float x) {
    const float magnitude = powf(10, floorf(log10f(x)));
    for (float m : {5.0f, 2.0f}) {
        if (m * magnitude <= x) {
            return m * magnitude;
        }
    }
    return magnitude;
}

// Scales the axis so the data fits and the four gridlines (one per row, through the
// middle of each key) land on round numbers, then relabels the axis and redraws
inline void rescale(History &h) {
    if (h.graph == nullptr) {
        return;
    }
    const uint32_t now = esphome::millis();
    float lo = NAN, hi = NAN;
    for_each_point(h, now, [&](const Point &p) {
        if (now - p.ms <= WINDOW_MS) {
            lo = std::isnan(lo) ? p.value : std::min(lo, p.value);
            hi = std::isnan(hi) ? p.value : std::max(hi, p.value);
        }
    });
    if (std::isnan(lo)) {
        lo = 0;
        hi = h.bounds[0];
    }

    // Gridlines sit half a step in from the edges, so the graph is 4 steps tall
    if (h.scale == streamdeck_gauge::Scale::log) {
        // Each gridline a round factor above the last, starting from a 1-2-5 number
        lo = std::max(lo, LOG_FLOOR);
        hi = std::max(hi, LOG_FLOOR);
        float first = 0, ratio = 0;
        for (float r : {2.0f, 5.0f, 10.0f, 100.0f, 1000.0f}) {
            ratio = r;
            first = nice_floor(lo * sqrtf(r));
            if (first * powf(r, ROWS - 0.5f) >= hi) {
                break;
            }
        }
        h.bottom = log10f(first) - log10f(ratio) / 2;
        h.per_pixel = log10f(ratio) / KEY_SIZE;
        for (int row = 0; row < ROWS; row++) {
            lv_label_set_text_fmt(h.axis[row], "%.0f", first * powf(ratio, ROWS - 1 - row));
        }
        lv_obj_invalidate(h.graph);
        return;
    }
    float step = nice_step(std::max((hi - lo) / 3.0f, 1.0f));
    float first = 0;
    for (;;) {
        first = roundf(lo / step) * step;
        if (first - step / 2 <= lo && first + (ROWS - 0.5f) * step >= hi) {
            break;
        }
        step = nice_step(step * 1.01f);
    }
    h.bottom = first - step / 2;
    h.per_pixel = step / KEY_SIZE;
    for (int row = 0; row < ROWS; row++) {
        lv_label_set_text_fmt(h.axis[row], "%.0f", first + (ROWS - 1 - row) * step);
    }
    lv_obj_invalidate(h.graph);
}

inline void draw(lv_event_t *event) {
    const History &h = *static_cast<History *>(lv_event_get_user_data(event));
    lv_layer_t *layer = lv_event_get_layer(event);
    lv_area_t area;
    lv_obj_get_coords(h.graph, &area);
    const int32_t width = lv_area_get_width(&area);
    auto y_of = [&](float value) { return area.y2 + 1 - (axis_of(h, value) - h.bottom) / h.per_pixel; };
    // lv_value_precise_t is an integer unless LV_USE_FLOAT is on
    auto point = [](float x, float y) {
        return lv_point_precise_t{static_cast<lv_value_precise_t>(lroundf(x)), static_cast<lv_value_precise_t>(lroundf(y))};
    };

    // Threshold bands, tinted in the gauge's colours
    lv_draw_rect_dsc_t rect;
    lv_draw_rect_dsc_init(&rect);
    rect.bg_opa = streamdeck_gauge::GRAPH_BAND_OPA;
    for (int band = 0; band < 4; band++) {
        const float top = band < 3 ? y_of(h.bounds[band]) : area.y1;
        const float bottom = band > 0 ? y_of(h.bounds[band - 1]) : area.y2 + 1;
        lv_area_t band_area = {area.x1, std::max<int32_t>(area.y1, lroundf(top)), area.x2,
                               std::min<int32_t>(area.y2, lroundf(bottom) - 1)};
        if (band_area.y1 <= band_area.y2) {
            rect.bg_color = lv_color_hex(streamdeck_gauge::BAND_COLOURS[band]);
            lv_draw_rect(layer, &rect, &band_area);
        }
    }

    lv_draw_line_dsc_t line;
    lv_draw_line_dsc_init(&line);
    line.color = lv_color_hex(GRID_COLOUR);
    line.width = 1;
    for (int row = 0; row < ROWS; row++) {
        const int32_t y = area.y1 + row * KEY_SIZE + KEY_SIZE / 2;
        line.p1 = point(area.x1, y);
        line.p2 = point(area.x2, y);
        lv_draw_line(layer, &line);
    }

    line.width = 3;
    line.round_start = 1;
    line.round_end = 1;
    const uint32_t now = esphome::millis();
    const float ms_per_pixel = float(WINDOW_MS) / width;
    bool have_last = false;
    Point last{};
    for_each_point(h, now, [&](const Point &p) {
        if (have_last && p.ms - last.ms <= GAP_MS) {
            const float x1 = area.x2 + 1 - (now - last.ms) / ms_per_pixel;
            const float x2 = area.x2 + 1 - (now - p.ms) / ms_per_pixel;
            // Split the segment where it crosses a threshold, so each piece gets its band's colour
            float from = 0;
            const int band1 = band_of(h, last.value), band2 = band_of(h, p.value);
            const int dir = band2 > band1 ? 1 : -1;
            for (int band = band1;; band += dir) {
                float to = 1;
                if (band != band2) {
                    const float threshold = h.bounds[dir > 0 ? band : band - 1];
                    to = (threshold - last.value) / (p.value - last.value);
                }
                const float v_from = last.value + (p.value - last.value) * from;
                const float v_to = last.value + (p.value - last.value) * to;
                line.color = lv_color_hex(LINE_COLOURS[band]);
                line.p1 = point(x1 + (x2 - x1) * from, y_of(v_from));
                line.p2 = point(x1 + (x2 - x1) * to, y_of(v_to));
                lv_draw_line(layer, &line);
                if (band == band2) {
                    break;
                }
                from = to;
            }
        }
        last = p;
        have_last = true;
    });
}

}  // namespace streamdeck_history

// Each gauge's history by its id (globals: are declared ahead of includes, so they can't
// hold this type)
inline streamdeck_history::History &streamdeck_history_get(const std::string &key) {
    static std::map<std::string, streamdeck_history::History *> histories;
    auto &h = histories[key];
    if (h == nullptr) {
        h = new streamdeck_history::History();
    }
    return *h;
}

// Called from the gauge's on_value with every reading
inline void streamdeck_history_record(streamdeck_history::History &h, float value) {
    using namespace streamdeck_history;
    if (std::isnan(value)) {
        return;
    }
    const uint32_t now = esphome::millis();
    // Within a sample's slot, the latest reading replaces it, so the right edge stays current
    if (h.count > 0 && now - h.sample_start < SAMPLE_MS) {
        h.samples[(h.head + h.count - 1) % SAMPLES] = {now, value};
    } else {
        h.sample_start = now;
        if (h.count == SAMPLES) {
            h.head = (h.head + 1) % SAMPLES;
            h.count--;
        }
        h.samples[(h.head + h.count) % SAMPLES] = {now, value};
        h.count++;
    }
    if (h.graph != nullptr && lv_obj_get_screen(h.graph) == lv_screen_active()) {
        rescale(h);
    }
}

// Called when the page opens, before the statistics come in
inline void streamdeck_history_attach(streamdeck_history::History &h, float low, float mid, float high,
                                      streamdeck_gauge::Scale scale, lv_obj_t *graph, lv_obj_t *axis0, lv_obj_t *axis1, lv_obj_t *axis2,
                                      lv_obj_t *axis3) {
    using namespace streamdeck_history;
    if (h.graph == nullptr) {
        h.bounds[0] = low;
        h.bounds[1] = mid;
        h.bounds[2] = high;
        h.scale = scale;
        h.graph = graph;
        h.axis[0] = axis0;
        h.axis[1] = axis1;
        h.axis[2] = axis2;
        h.axis[3] = axis3;
        lv_obj_add_event_cb(graph, draw, LV_EVENT_DRAW_MAIN, &h);
    }
    rescale(h);
}

// Parses "minutes_ago:mean,..." from the statistics response template
inline void streamdeck_history_set_stats(streamdeck_history::History &h, const char *text) {
    using namespace streamdeck_history;
    const uint32_t now = esphome::millis();
    h.stats.clear();
    float minutes, value;
    int consumed;
    while (sscanf(text, "%f:%f%n", &minutes, &value, &consumed) == 2) {
        h.stats.push_back({now - static_cast<uint32_t>(minutes * 60000), value});
        text += consumed;
        if (*text == ',') {
            text++;
        }
    }
    rescale(h);
}
