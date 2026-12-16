#pragma once

// Fills a held key with translucent green from the bottom up, so it's full right as the
// long press fires. The key bezels hide the outer few pixels, so this covers the whole
// face instead of tracing the edge. Keys with a long press action call
// streamdeck_hold_progress(event, hold_ms) from on_press. Keys held together each get
// their own fill.

#include <vector>

#include "esphome/components/lvgl/lvgl_esphome.h"

namespace streamdeck_hold {

static constexpr uint32_t COLOR = 0x00FF00;
static constexpr lv_opa_t OPACITY = LV_OPA_50;

struct Hold {
    lv_obj_t *fill{};
    lv_obj_t *key{};
    lv_timer_t *timer{};
    uint32_t start{};
    uint32_t duration{};
};

// Never freed, so the timers can keep pointers to them
inline std::vector<Hold *> holds;

inline void hide(Hold *hold) {
    lv_obj_add_flag(hold->fill, LV_OBJ_FLAG_HIDDEN);
    if (hold->timer != nullptr) {
        lv_timer_delete(hold->timer);
        hold->timer = nullptr;
    }
    hold->key = nullptr;
}

inline void tick(lv_timer_t *timer) {
    auto *hold = static_cast<Hold *>(lv_timer_get_user_data(timer));
    // Gone once the key is let go, or a long press switched pages underneath it
    if (hold->key == nullptr || !lv_obj_has_state(hold->key, LV_STATE_PRESSED) ||
        lv_obj_get_screen(hold->key) != lv_screen_active()) {
        hide(hold);
        return;
    }

    lv_area_t area;
    lv_obj_get_coords(hold->key, &area);
    const uint32_t elapsed = std::min(lv_tick_elaps(hold->start), hold->duration);
    const int32_t height = lv_area_get_height(&area) * elapsed / hold->duration;
    if (height <= 0) {
        return;
    }
    lv_obj_set_pos(hold->fill, area.x1, area.y2 + 1 - height);
    lv_obj_set_size(hold->fill, lv_area_get_width(&area), height);
    lv_obj_remove_flag(hold->fill, LV_OBJ_FLAG_HIDDEN);
}

}  // namespace streamdeck_hold

inline void streamdeck_hold_progress(lv_event_t *event, uint32_t hold_ms) {
    using namespace streamdeck_hold;
    auto *key = static_cast<lv_obj_t *>(lv_event_get_current_target(event));
    // The key's own fill if it's somehow still going, else any idle one
    Hold *hold = nullptr;
    for (Hold *h : holds) {
        if (h->key == key) {
            hold = h;
            break;
        }
        if (h->key == nullptr && hold == nullptr) {
            hold = h;
        }
    }
    if (hold == nullptr) {
        hold = new Hold();
        hold->fill = lv_obj_create(lv_layer_top());
        lv_obj_remove_style_all(hold->fill);
        lv_obj_set_style_bg_color(hold->fill, lv_color_hex(COLOR), LV_PART_MAIN);
        lv_obj_set_style_bg_opa(hold->fill, OPACITY, LV_PART_MAIN);
        lv_obj_remove_flag(hold->fill, LV_OBJ_FLAG_CLICKABLE);
        lv_obj_add_flag(hold->fill, LV_OBJ_FLAG_HIDDEN);
        holds.push_back(hold);
    }
    hide(hold);
    hold->key = key;
    hold->start = lv_tick_get();
    hold->duration = hold_ms;
    hold->timer = lv_timer_create(tick, 20, hold);
}
