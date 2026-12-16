#pragma once

#include "esphome/core/component.h"
#include "esphome/core/helpers.h"
#include "esphome/components/display/display.h"
#include "../streamdeck.h"

#include "driver/jpeg_encode.h"

namespace esphome {
namespace streamdeck {

// One canvas covering every key; changed keys get JPEG-encoded and sent on their own
class StreamDeckDisplay : public esphome::display::Display, public esphome::Parented<StreamDeck> {
public:
    void set_layout(uint8_t columns, uint8_t rows, uint8_t key_pixels) {
        this->columns = columns;
        this->rows = rows;
        this->key_pixels = key_pixels;
    }
    void set_jpeg_quality(uint8_t quality) { this->jpeg_quality = quality; }

    void setup() override;
    void loop() override;
    void update() override { this->do_update_(); }
    void dump_config() override;
    float get_setup_priority() const override { return esphome::setup_priority::PROCESSOR; }

    esphome::display::DisplayType get_display_type() override { return esphome::display::DISPLAY_TYPE_COLOR; }
    void draw_pixel_at(int x, int y, esphome::Color color) override;
    void draw_pixels_at(int x_start, int y_start, int w, int h, const uint8_t* ptr, esphome::display::ColorOrder order,
                        esphome::display::ColorBitness bitness, bool big_endian, int x_offset, int y_offset,
                        int x_pad) override;
    void fill(esphome::Color color) override;

protected:
    int get_width_internal() override { return this->columns * this->key_pixels; }
    int get_height_internal() override { return this->rows * this->key_pixels; }

    enum FlushResult { FLUSH_SENT, FLUSH_UNCHANGED, FLUSH_FAILED };

    void mark_dirty(int x_start, int y_start, int x_end, int y_end);
    FlushResult flush_key(uint8_t key);

    uint8_t columns{0};
    uint8_t rows{0};
    uint8_t key_pixels{0};
    uint8_t jpeg_quality{90};

    // Native-endian RGB565, row-major over the whole deck
    uint16_t* canvas{nullptr};

    jpeg_encoder_handle_t encoder{nullptr};
    uint16_t* encode_in{nullptr};
    size_t encode_in_size{0};
    uint8_t* encode_out{nullptr};
    size_t encode_out_size{0};

    uint32_t dirty_mask{0};
    uint32_t sent_mask{0};
    uint32_t sent_crc[MAX_KEYS]{};
    uint32_t generation{0};
    uint8_t next_key{0};
    bool layout_warned{false};
};

}
}
