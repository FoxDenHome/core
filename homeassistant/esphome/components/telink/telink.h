#pragma once

#include "esphome/core/component.h"
#include "esphome/core/defines.h"
#include "esphome/components/ble_client/ble_client.h"
#ifdef USE_BINARY_SENSOR
#include "esphome/components/binary_sensor/binary_sensor.h"
#endif
#include <math.h>
#include <string>

namespace esphome {
namespace telink {

inline uint8_t float_to_level(float value) {
    return static_cast<uint8_t>(lroundf(fminf(fmaxf(value, 0.0f), 1.0f) * 255.0f));
}

class Telink : public esphome::Component, public esphome::ble_client::BLEClientNode {
public:
    Telink();

    void setup() override;
    void dump_config() override;
    void gattc_event_handler(esp_gattc_cb_event_t event, esp_gatt_if_t gattc_if, esp_ble_gattc_cb_param_t* param) override;

    void set_mesh_name(const std::string& mesh_name);
    void set_mesh_password(const std::string& mesh_password);
#ifdef USE_BINARY_SENSOR
    void set_connected_sensor(esphome::binary_sensor::BinarySensor* sensor) { this->connected_sensor = sensor; }
#endif

    void set_rgb(uint8_t red, uint8_t green, uint8_t blue);
    void set_laser(uint8_t laser);
    void set_motor(uint8_t motor);
    void set_breathe(bool breathe);

    bool get_is_paired() { return this->is_paired; }

protected:
    void handle_notify(const uint8_t* payload, uint16_t payload_len);
    bool handle_pairing_data(const uint8_t* payload, uint16_t payload_len);
    void shutdown();
    void publish_connected(bool connected);

    void schedule_light_update();
    void send_light_update();
    void send_pairing_request();
    void send_command(const uint8_t command, const uint8_t* payload, const int payload_len, uint16_t mesh_address = 0);
    bool write_char(uint16_t handle, esp_gatt_write_type_t write_type, const uint8_t* data, uint16_t len);
    void make_ivm(uint8_t* ivm, const uint32_t sequence_number);
    void make_ivs(uint8_t* ivm, const uint8_t* payload);

    uint8_t light_red{0xFF};
    uint8_t light_green{0xFF};
    uint8_t light_blue{0xFF};
    uint8_t light_motor{0xFF};
    uint8_t light_laser{0xFF};
    uint8_t light_brightness{0xFF};
    bool light_breathe{false};

    uint8_t session_key[16];
    uint8_t mesh_password[16];
    uint8_t name[16];
    uint8_t mac[6];
    uint8_t reversed_mac[6];
    uint32_t sequence_number{1337};
    bool is_paired{false};

    uint8_t login_random[8];
    uint16_t mesh_address{0};
    uint16_t vendor_id{0x0211};

    uint16_t notify_handle{0};
    uint16_t command_handle{0};
    uint16_t pairing_handle{0};
    esp_gatt_write_type_t notify_write_type{ESP_GATT_WRITE_TYPE_RSP};
    esp_gatt_write_type_t command_write_type{ESP_GATT_WRITE_TYPE_RSP};
    esp_gatt_write_type_t pairing_write_type{ESP_GATT_WRITE_TYPE_RSP};

#ifdef USE_BINARY_SENSOR
    esphome::binary_sensor::BinarySensor* connected_sensor{nullptr};
#endif
};

}
}
