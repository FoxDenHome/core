#pragma once

#include "esphome/core/component.h"
#include "esphome/core/defines.h"
#include "esphome/core/helpers.h"
#include "esphome/components/usb_host/usb_host.h"
#ifdef USE_BINARY_SENSOR
#include "esphome/components/binary_sensor/binary_sensor.h"
#endif
#include <atomic>

namespace esphome {
namespace streamdeck {

// Every image report is this big, header included, even the last short page
static constexpr size_t REPORT_SIZE = 1024;
static constexpr size_t MAX_KEYS = 32;
// Largest JPEG accepted per key; a 96px key at quality 90 is usually 4-8 KB
static constexpr size_t MAX_IMAGE_SIZE = 32 * 1024;

struct StreamDeckModel {
    uint16_t pid;
    const char* name;
    uint8_t columns;
    uint8_t rows;
    uint8_t key_pixels;
};

// "Gen 2" decks: JPEG keys, 1024-byte image reports, 32-byte feature reports
const StreamDeckModel* find_model(uint16_t pid);

class StreamDeck : public esphome::usb_host::USBClient {
public:
    StreamDeck(uint16_t vid, uint16_t pid) : USBClient(vid, pid) {}

    void setup() override;
    void loop() override;
    void dump_config() override;

#ifdef USE_BINARY_SENSOR
    void set_key_sensor(uint8_t key, esphome::binary_sensor::BinarySensor* sensor) { this->key_sensors[key] = sensor; }
#endif

    // 0 turns the backlight off
    void set_brightness(uint8_t percent);

    // Copies the JPEG; replaces anything still queued for that key
    bool set_key_image(uint8_t key, const uint8_t* jpeg, size_t len);

    // Set once the deck is reset and ready to take images
    bool is_ready() const { return this->ready; }
    // Bumped every time a deck becomes ready, so the display knows to repaint everything
    uint32_t get_generation() const { return this->generation; }
    const StreamDeckModel* get_model() const { return this->model; }
    // Bit per key, as last published to the binary sensors
    uint32_t get_key_state() const { return this->published_key_state; }

protected:
    void on_connected() override;
    void on_disconnected() override;

    bool send_feature_report(const uint8_t* data, size_t len, bool notify);
    void start_reading();
    void handle_input(const esphome::usb_host::TransferStatus& status);
    void send_images();
    void publish_keys();

    const StreamDeckModel* model{nullptr};
    uint8_t key_count{0};
    uint8_t interface_number{0};
    uint8_t in_ep{0};
    uint16_t in_size{0};
    uint8_t out_ep{0};
    bool interface_claimed{false};
    uint32_t generation{0};

    uint8_t brightness{100};
    bool brightness_dirty{true};

    // Shared between the USB task and the main loop
    std::atomic<bool> ready{false};
    std::atomic<bool> reset_done{false};
    std::atomic<bool> reading{false};
    uint32_t last_read_attempt{0};
    std::atomic<uint32_t> key_state{0};
    std::atomic<uint8_t> out_in_flight{0};
    std::atomic<uint16_t> transfer_errors{0};
    std::atomic<uint16_t> last_error{0};
    uint32_t last_error_log{0};
    uint32_t published_key_state{0};
    bool keys_published{false};

    // Latest image per key, waiting to be sent
    uint8_t* pending_data{nullptr};
    uint16_t pending_len[MAX_KEYS]{};
    uint32_t pending_mask{0};
    uint8_t next_key{0};

    // Image currently going out, copied so a newer image can queue up behind it
    uint8_t* send_data{nullptr};
    size_t send_len{0};
    size_t send_offset{0};
    uint16_t send_page{0};
    uint8_t send_key{0};
    bool sending{false};

#ifdef USE_BINARY_SENSOR
    esphome::binary_sensor::BinarySensor* key_sensors[MAX_KEYS]{};
#endif
};

}
}
