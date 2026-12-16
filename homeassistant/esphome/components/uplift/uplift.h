#pragma once

#include "esphome/core/component.h"
#include "esphome/core/defines.h"
#include "esphome/components/uart/uart.h"
#include "esphome/components/output/binary_output.h"
#ifdef USE_SENSOR
#include "esphome/components/sensor/sensor.h"
#endif

namespace esphome {
namespace uplift {

class Uplift : public esphome::Component, public esphome::uart::UARTDevice {
public:
    void setup() override;
    void loop() override;
    void dump_config() override;

    void set_bit1_output(esphome::output::BinaryOutput* output) { this->bit1_output = output; }
    void set_bit2_output(esphome::output::BinaryOutput* output) { this->bit2_output = output; }
    void set_bit4_output(esphome::output::BinaryOutput* output) { this->bit4_output = output; }
#ifdef USE_SENSOR
    void set_height_sensor(esphome::sensor::Sensor* sensor) { this->height_sensor = sensor; }
#endif

    void press_preset(uint8_t preset);

protected:
    void handle_packet();
    void set_preset_outputs(uint8_t mask, bool state);

    esphome::output::BinaryOutput* bit1_output{nullptr};
    esphome::output::BinaryOutput* bit2_output{nullptr};
    esphome::output::BinaryOutput* bit4_output{nullptr};
#ifdef USE_SENSOR
    esphome::sensor::Sensor* height_sensor{nullptr};
#endif

    uint32_t last_serial_data{0};
    uint8_t serial_buffer[4]; // PACKET_LENGTH
    uint8_t serial_buffer_pos{0};
    uint16_t last_height{0};
    uint32_t last_height_update{0};

    uint16_t last_error_code{0};
    uint16_t last_reset_code{0};
    uint8_t last_save_preset{0xFE};
    uint8_t last_command{0};
};

}
}
