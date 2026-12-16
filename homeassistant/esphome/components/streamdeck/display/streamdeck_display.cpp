#include "streamdeck_display.h"
#include "esphome/components/display/display_color_utils.h"
#include "esphome/core/log.h"

#include <algorithm>
#include <cstring>
#include "esp_rom_crc.h"

namespace esphome {
namespace streamdeck {

using esphome::display::ColorUtil;

static const char* const TAG = "streamdeck.display";

// Encoding is fast on the P4, but don't hold up the main loop with a full repaint at once
static constexpr uint8_t MAX_KEYS_PER_LOOP = 8;

void StreamDeckDisplay::setup() {
    const size_t pixels = this->get_width_internal() * this->get_height_internal();
    esphome::RAMAllocator<uint16_t> allocator;
    this->canvas = allocator.allocate(pixels);
    if (this->canvas == nullptr) {
        ESP_LOGE(TAG, "Failed to allocate %zu byte canvas", pixels * 2);
        this->mark_failed();
        return;
    }
    memset(this->canvas, 0, pixels * 2);

    jpeg_encode_engine_cfg_t engine_cfg = {
        .intr_priority = 0,
        .timeout_ms = 100,
    };
    if (jpeg_new_encoder_engine(&engine_cfg, &this->encoder) != ESP_OK) {
        ESP_LOGE(TAG, "Failed to create JPEG encoder");
        this->mark_failed();
        return;
    }

    const size_t key_area = this->key_pixels * this->key_pixels;
    jpeg_encode_memory_alloc_cfg_t in_cfg = {.buffer_direction = JPEG_ENC_ALLOC_INPUT_BUFFER};
    jpeg_encode_memory_alloc_cfg_t out_cfg = {.buffer_direction = JPEG_ENC_ALLOC_OUTPUT_BUFFER};
    this->encode_in = static_cast<uint16_t*>(jpeg_alloc_encoder_mem(key_area * 2, &in_cfg, &this->encode_in_size));
    // A JPEG can come out larger than the raw pixels for noisy content; this is plenty for a key
    this->encode_out = static_cast<uint8_t*>(jpeg_alloc_encoder_mem(key_area * 3, &out_cfg, &this->encode_out_size));
    if (this->encode_in == nullptr || this->encode_out == nullptr) {
        ESP_LOGE(TAG, "Failed to allocate JPEG buffers");
        this->mark_failed();
        return;
    }

    this->dirty_mask = 0xFFFFFFFF;
}

void StreamDeckDisplay::dump_config() {
    LOG_DISPLAY("", "Stream Deck Display", this);
    ESP_LOGCONFIG(TAG,
                  "  Layout: %ux%u keys, %upx\n"
                  "  JPEG quality: %u",
                  this->columns, this->rows, this->key_pixels, this->jpeg_quality);
}

void StreamDeckDisplay::mark_dirty(int x_start, int y_start, int x_end, int y_end) {
    const int px = this->key_pixels;
    for (int row = y_start / px; row <= (y_end - 1) / px; row++) {
        for (int column = x_start / px; column <= (x_end - 1) / px; column++) {
            this->dirty_mask |= 1u << (row * this->columns + column);
        }
    }
}

void StreamDeckDisplay::draw_pixel_at(int x, int y, esphome::Color color) {
    if (x < 0 || y < 0 || x >= this->get_width_internal() || y >= this->get_height_internal() ||
        this->canvas == nullptr) {
        return;
    }
    this->canvas[y * this->get_width_internal() + x] = ColorUtil::color_to_565(color);
    this->dirty_mask |= 1u << ((y / this->key_pixels) * this->columns + x / this->key_pixels);
}

void StreamDeckDisplay::draw_pixels_at(int x_start, int y_start, int w, int h, const uint8_t* ptr,
                                       esphome::display::ColorOrder order, esphome::display::ColorBitness bitness,
                                       bool big_endian, int x_offset, int y_offset, int x_pad) {
    // LVGL's native format; anything else takes the per-pixel path
    if (bitness != esphome::display::COLOR_BITNESS_565 || order != esphome::display::COLOR_ORDER_RGB || big_endian ||
        this->canvas == nullptr) {
        Display::draw_pixels_at(x_start, y_start, w, h, ptr, order, bitness, big_endian, x_offset, y_offset, x_pad);
        return;
    }

    const int width = this->get_width_internal();
    const int x_end = std::min(x_start + w, width);
    const int y_end = std::min(y_start + h, this->get_height_internal());
    const int x_skip = std::max(0, -x_start);
    const int y_skip = std::max(0, -y_start);
    if (x_start + x_skip >= x_end || y_start + y_skip >= y_end) {
        return;
    }

    const int stride = x_offset + w + x_pad;
    const auto* src = reinterpret_cast<const uint16_t*>(ptr);
    const size_t row_bytes = (x_end - x_start - x_skip) * 2;
    for (int y = y_start + y_skip; y < y_end; y++) {
        const uint16_t* src_row = src + (y_offset + y - y_start) * stride + x_offset + x_skip;
        memcpy(this->canvas + y * width + x_start + x_skip, src_row, row_bytes);
    }
    this->mark_dirty(x_start + x_skip, y_start + y_skip, x_end, y_end);
}

void StreamDeckDisplay::fill(esphome::Color color) {
    if (this->canvas == nullptr) {
        return;
    }
    const uint16_t value = ColorUtil::color_to_565(color);
    const size_t pixels = this->get_width_internal() * this->get_height_internal();
    std::fill(this->canvas, this->canvas + pixels, value);
    this->dirty_mask = 0xFFFFFFFF;
}

StreamDeckDisplay::FlushResult StreamDeckDisplay::flush_key(uint8_t key) {
    const int px = this->key_pixels;
    const int width = this->get_width_internal();
    const uint16_t* src = this->canvas + (key / this->columns) * px * width + (key % this->columns) * px;

    // The deck shows images rotated by 180 degrees
    for (int y = 0; y < px; y++) {
        const uint16_t* src_row = src + y * width;
        uint16_t* dst_row = this->encode_in + (px - 1 - y) * px;
        for (int x = 0; x < px; x++) {
            dst_row[px - 1 - x] = src_row[x];
        }
    }

    // LVGL and lambdas redraw more than actually changed, so skip keys that look the same
    const uint32_t crc = esp_rom_crc32_le(0, reinterpret_cast<const uint8_t*>(this->encode_in), px * px * 2);
    if ((this->sent_mask & (1u << key)) && this->sent_crc[key] == crc) {
        return FLUSH_UNCHANGED;
    }

    jpeg_encode_cfg_t encode_cfg = {
        .height = static_cast<uint32_t>(px),
        .width = static_cast<uint32_t>(px),
        .src_type = JPEG_ENCODE_IN_FORMAT_RGB565,
        .sub_sample = JPEG_DOWN_SAMPLING_YUV420,
        .image_quality = this->jpeg_quality,
    };
    uint32_t out_size = 0;
    esp_err_t err = jpeg_encoder_process(this->encoder, &encode_cfg, reinterpret_cast<const uint8_t*>(this->encode_in),
                                         px * px * 2, this->encode_out, this->encode_out_size, &out_size);
    if (err != ESP_OK) {
        ESP_LOGW(TAG, "JPEG encode of key %u failed: %s", key, esp_err_to_name(err));
        return FLUSH_FAILED;
    }

    if (!this->parent_->set_key_image(key, this->encode_out, out_size)) {
        return FLUSH_FAILED;
    }
    this->sent_crc[key] = crc;
    this->sent_mask |= 1u << key;
    return FLUSH_SENT;
}

void StreamDeckDisplay::loop() {
    if (!this->parent_->is_ready()) {
        return;
    }

    const StreamDeckModel* model = this->parent_->get_model();
    if (model == nullptr || model->columns != this->columns || model->rows != this->rows ||
        model->key_pixels != this->key_pixels) {
        if (!this->layout_warned && model != nullptr) {
            ESP_LOGE(TAG, "Connected %s doesn't match the configured display model", model->name);
            this->layout_warned = true;
        }
        return;
    }

    // A freshly (re)connected deck was reset and shows nothing, so everything goes out again
    if (this->parent_->get_generation() != this->generation) {
        this->generation = this->parent_->get_generation();
        this->sent_mask = 0;
        this->dirty_mask = 0xFFFFFFFF;
    }

    // Only encodes count against the budget, and each loop picks up where the last one
    // stopped: a lambda redrawing everything every update would otherwise keep the first
    // keys dirty and starve the rest
    const uint8_t keys = this->columns * this->rows;
    uint8_t encoded = 0;
    for (uint8_t i = 0; i < keys && encoded < MAX_KEYS_PER_LOOP; i++) {
        const uint8_t key = this->next_key;
        this->next_key = (this->next_key + 1) % keys;
        if (!(this->dirty_mask & (1u << key))) {
            continue;
        }
        switch (this->flush_key(key)) {
            case FLUSH_SENT:
                encoded++;
                this->dirty_mask &= ~(1u << key);
                break;
            case FLUSH_UNCHANGED:
                this->dirty_mask &= ~(1u << key);
                break;
            case FLUSH_FAILED:
                encoded++;
                break;
        }
    }
}

}
}
