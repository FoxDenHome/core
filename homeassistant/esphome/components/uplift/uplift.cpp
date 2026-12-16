#include "uplift.h"
#include "esphome/core/hal.h"
#include "esphome/core/log.h"
#include <string.h>

#define PACKET_THRESHOLD_MS 5
#define PACKET_LENGTH 4
#define HEIGHT_MIN 500
#define HEIGHT_MAX 1500
#define HEIGHT_THROTTLE 100
#define BUTTON_PRESS_MS 100

#define DISP_HEIGHT 0x01
#define DISP_ERROR 0x02
#define DISP_RESET 0x04
#define DISP_SAVE 0x06

#define KEY_BIT1 0b001
#define KEY_BIT2 0b010
#define KEY_BIT4 0b100

namespace esphome {
namespace uplift {

static const char* const TAG = "uplift";

// Keypad line combinations for presets 1-4
static const uint8_t PRESET_MASKS[] = {
    KEY_BIT1 | KEY_BIT2,
    KEY_BIT4,
    KEY_BIT1 | KEY_BIT4,
    KEY_BIT2 | KEY_BIT4,
};

void Uplift::setup() {
    this->last_serial_data = millis();
    this->last_height_update = millis();
    this->serial_buffer_pos = 0;
    memset(this->serial_buffer, 0, sizeof(this->serial_buffer));
}

void Uplift::dump_config() {
    ESP_LOGCONFIG(TAG, "Uplift Desk");
#ifdef USE_SENSOR
    LOG_SENSOR("  ", "Height", this->height_sensor);
#endif
}

void Uplift::loop() {
    const uint32_t now = millis();
    while (this->available()) {
        if (now - this->last_serial_data > PACKET_THRESHOLD_MS) {
            this->serial_buffer_pos = 0;
        }
        this->last_serial_data = now;
        this->serial_buffer[this->serial_buffer_pos] = this->read();
        if (++this->serial_buffer_pos >= PACKET_LENGTH) {
            this->handle_packet();
            this->serial_buffer_pos = 0;
        }
    }
}

void Uplift::set_preset_outputs(uint8_t mask, bool state) {
    if ((mask & KEY_BIT1) && this->bit1_output != nullptr) {
        this->bit1_output->set_state(state);
    }
    if ((mask & KEY_BIT2) && this->bit2_output != nullptr) {
        this->bit2_output->set_state(state);
    }
    if ((mask & KEY_BIT4) && this->bit4_output != nullptr) {
        this->bit4_output->set_state(state);
    }
}

void Uplift::press_preset(uint8_t preset) {
    if (preset < 1 || preset > sizeof(PRESET_MASKS)) {
        ESP_LOGW(TAG, "Invalid preset %u", preset);
        return;
    }

    const uint8_t mask = PRESET_MASKS[preset - 1];
    ESP_LOGD(TAG, "Pressing preset %u", preset);
    // Release any still-held combination from a previous press first
    this->set_preset_outputs(KEY_BIT1 | KEY_BIT2 | KEY_BIT4, false);
    this->set_preset_outputs(mask, true);
    this->set_timeout("preset_release", BUTTON_PRESS_MS, [this, mask]() {
        this->set_preset_outputs(mask, false);
    });
}

void Uplift::handle_packet() {
    if (this->serial_buffer[0] != 0x01) {
        return;
    }

    const uint8_t command = this->serial_buffer[1];
    const bool command_changed = command != this->last_command;
    this->last_command = command;

    const uint16_t value = ((uint16_t)this->serial_buffer[2] << 8) | (uint16_t)this->serial_buffer[3];
    const uint32_t now = millis();
    switch (command) {
        case DISP_HEIGHT: {
            if (value != this->last_height && value >= HEIGHT_MIN && value <= HEIGHT_MAX && now - this->last_height_update >= HEIGHT_THROTTLE) {
                this->last_height = value;
                this->last_height_update = now;
#ifdef USE_SENSOR
                if (this->height_sensor != nullptr) {
                    this->height_sensor->publish_state(value);
                }
#endif
            }
            break;
        }
        case DISP_ERROR: {
            if (value != this->last_error_code || command_changed) {
                ESP_LOGW(TAG, "Error code %x", value);
                this->last_error_code = value;
            }
            break;
        }
        case DISP_RESET: {
            if (value != this->last_reset_code || command_changed) {
                ESP_LOGW(TAG, "Reset code %x", value);
                this->last_reset_code = value;
            }
            break;
        }
        case DISP_SAVE: { // S-X / save preset
            if (this->serial_buffer[3] != 0) {
                return;
            }

            uint8_t preset = 0xFF;
            switch (this->serial_buffer[2]) {
                case 0b0000:
                    preset = 0;
                    break;
                case 0b0001:
                    preset = 1;
                    break;
                case 0b0010:
                    preset = 2;
                    break;
                case 0b0100:
                    preset = 3;
                    break;
                case 0b1000:
                    preset = 4;
                    break;
            }

            if (preset != this->last_save_preset) {
                ESP_LOGI(TAG, "Save preset %d", preset);
                this->last_save_preset = preset;
            }
            break;
        }
    }
}

}
}
