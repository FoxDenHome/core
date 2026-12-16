#include "streamdeck_lvgl.h"
#ifdef USE_LVGL

namespace esphome {
namespace streamdeck {

void StreamDeckLvglInput::setup() {
    for (Pointer& pointer : this->pointers) {
        pointer.parent = this;
        pointer.indev = lv_indev_create();
        lv_indev_set_type(pointer.indev, LV_INDEV_TYPE_POINTER);
        lv_indev_set_disp(pointer.indev, this->lvgl->get_disp());
        lv_indev_set_long_press_time(pointer.indev, this->long_press_time);
        lv_indev_set_long_press_repeat_time(pointer.indev, this->long_press_repeat_time);
        lv_indev_set_user_data(pointer.indev, &pointer);
        lv_indev_set_read_cb(pointer.indev, read);
    }
}

void StreamDeckLvglInput::loop() {
    const uint32_t keys = this->parent_->get_key_state();
    if (keys == this->last_keys) {
        return;
    }

    uint32_t taken = 0;
    for (Pointer& pointer : this->pointers) {
        if (pointer.key < 0) {
            continue;
        }
        if (keys & (1u << pointer.key)) {
            taken |= 1u << pointer.key;
        } else {
            pointer.key = -1;
            pointer.releasing = true;
        }
    }

    // Only keys pressed since last time, so a key that found no free pointer stays ignored
    // instead of turning into a press later on
    uint32_t pressed = keys & ~this->last_keys & ~taken;
    for (Pointer& pointer : this->pointers) {
        if (pressed == 0) {
            break;
        }
        if (pointer.key >= 0 || pointer.releasing) {
            continue;
        }
        pointer.key = __builtin_ctz(pressed);
        pressed &= pressed - 1;
    }

    this->last_keys = keys;
    this->lvgl->maybe_wakeup();
}

void StreamDeckLvglInput::read(lv_indev_t* indev, lv_indev_data_t* data) {
    auto* pointer = static_cast<Pointer*>(lv_indev_get_user_data(indev));
    pointer->releasing = false;
    const StreamDeckModel* model = pointer->parent->parent_->get_model();
    if (pointer->key < 0 || model == nullptr || pointer->parent->lvgl->is_paused()) {
        data->state = LV_INDEV_STATE_RELEASED;
        return;
    }
    lv_display_t* disp = lv_indev_get_display(indev);
    const int32_t key_width = lv_display_get_horizontal_resolution(disp) / model->columns;
    const int32_t key_height = lv_display_get_vertical_resolution(disp) / model->rows;
    data->point.x = (pointer->key % model->columns) * key_width + key_width / 2;
    data->point.y = (pointer->key / model->columns) * key_height + key_height / 2;
    data->state = LV_INDEV_STATE_PRESSED;
}

}
}

#endif
