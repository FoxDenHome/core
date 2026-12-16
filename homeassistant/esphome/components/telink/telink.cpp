#include "telink.h"
#include "esphome/core/helpers.h"
#include "esphome/core/log.h"
#include <string.h>
#include <aes/esp_aes.h>

#define BLE_GATT_OP_PAIR_ENC_REQ 0x0C
#define BLE_GATT_OP_PAIR_ENC_RSP 0x0D
#define BLE_GATT_OP_PAIR_ENC_FAIL 0x0E

#define COMMAND_FIND_MESH 0xE4
#define COMMAND_LIGHT_CONTROL 0xF0
#define MESH_ADDRESS_BROADCAST 0xFFFF

#define LIGHT_SET_DIRECT 71

#define TELINK_SERVICE_UUID "00010203-0405-0607-0809-0a0b0c0d1910"
#define TELINK_NOTIFY_UUID "00010203-0405-0607-0809-0a0b0c0d1911"
#define TELINK_COMMAND_UUID "00010203-0405-0607-0809-0a0b0c0d1912"
#define TELINK_PAIRING_UUID "00010203-0405-0607-0809-0a0b0c0d1914"

#define PLAIN_HEADER_LEN_COMMAND 3
#define PLAIN_HEADER_LEN_NOTIFY 5

static void bytes_xor(uint8_t* dst, const uint8_t* src1, const uint8_t* src2, const int len) {
    for (int i = 0; i < len; i++) {
        dst[i] = src1[i] ^ src2[i];
    }
}

#define bytes_xor_16(dst, src1, src2) bytes_xor(dst, src1, src2, 16)

static void reverse_len(uint8_t* dst, const uint8_t* src, const int len) {
    const int imax = len - 1;
    for (int i = 0; i <= imax; i++) {
        dst[imax - i] = src[i];
    }
}

#define reverse_16(dst, src) reverse_len(dst, src, 16)

static void telink_aes_att_encrypt(uint8_t* dst, const uint8_t *key, const uint8_t *data) {
    uint8_t tmp[16];
    esp_aes_context ctx;
    esp_aes_init(&ctx);

    uint8_t key_reversed[16];
    reverse_16(key_reversed, key);
    esp_aes_setkey(&ctx, key_reversed, 128);

    reverse_16(tmp, data);
    esp_aes_crypt_ecb(&ctx, ESP_AES_ENCRYPT, tmp, tmp);
    reverse_16(dst, tmp);
}

static void telink_aes_ivm_encrypt(uint8_t* dst, const uint8_t *key, const uint8_t* ivm, const uint8_t *payload, const int payload_len, const int plain_header_len) {
    memcpy(dst, payload, payload_len);

    const int offset_after_check = plain_header_len + 2;
    const int encrypted_len = payload_len - offset_after_check;

    // Stage 1
    uint8_t ivm_padded[16];
    memset(ivm_padded, 0, 16);
    memcpy(ivm_padded, ivm, 8);
    ivm_padded[8] = encrypted_len;

    uint8_t encrypted_1[16];
    telink_aes_att_encrypt(encrypted_1, key, ivm_padded);
    for (int i = 0; i < encrypted_len; i++) {
        encrypted_1[i] ^= payload[i + offset_after_check];
    }
    uint8_t encrypted_2[16];
    telink_aes_att_encrypt(encrypted_2, key, encrypted_1);
    dst[plain_header_len] = encrypted_2[0];
    dst[plain_header_len + 1] = encrypted_2[1];

    // Stage 2
    ivm_padded[0] = 0;
    memcpy(ivm_padded + 1, ivm, 8);
    telink_aes_att_encrypt(encrypted_1, key, ivm_padded);
    for (int i = 0; i < encrypted_len; i++) {
        dst[i + offset_after_check] ^= encrypted_1[i];
    }
}

static int telink_aes_ivm_decrypt(uint8_t* dst, const uint8_t *key, const uint8_t* ivm, const uint8_t *payload, const int payload_len, const int plain_header_len) {
    memcpy(dst, payload, payload_len);

    const int offset_after_check = plain_header_len + 2;
    const int encrypted_len = payload_len - offset_after_check;

    // Stage 2
    uint8_t ivm_padded[16];
    memset(ivm_padded, 0, 16);
    memcpy(ivm_padded + 1, ivm, 8);

    uint8_t encrypted_1[16];
    telink_aes_att_encrypt(encrypted_1, key, ivm_padded);
    for (int i = 0; i < encrypted_len; i++) {
        dst[i + offset_after_check] ^= encrypted_1[i];
    }

    // Stage 1
    memcpy(ivm_padded, ivm, 8);
    ivm_padded[8] = encrypted_len;

    telink_aes_att_encrypt(encrypted_1, key, ivm_padded);
    for (int i = 0; i < encrypted_len; i++) {
        encrypted_1[i] ^= dst[i + offset_after_check];
    }
    uint8_t encrypted_2[16];
    telink_aes_att_encrypt(encrypted_2, key, encrypted_1);

    if (memcmp(dst + plain_header_len, encrypted_2, 2)) {
        ESP_LOGW("telink_decrypt", "Encryption check mismatch: packet=[%02x %02x] computed=[%02x %02x]", dst[plain_header_len], dst[plain_header_len + 1], encrypted_2[0], encrypted_2[1]);
        return -1;
    }
    return 0;
}

#define COMMAND_BASE_LEN (3 + 2 + 2 + 1 + 2)
#define COMMAND_MAX_PAYLOAD 10
#define COMMAND_FULL_LEN (COMMAND_BASE_LEN + COMMAND_MAX_PAYLOAD)

namespace esphome {
namespace telink {

static const char* const TAG = "telink";

static esp_gatt_write_type_t pick_write_type(const esp_gatt_char_prop_t properties) {
    if (properties & ESP_GATT_CHAR_PROP_BIT_WRITE) {
        return ESP_GATT_WRITE_TYPE_RSP;
    }
    return ESP_GATT_WRITE_TYPE_NO_RSP;
}

Telink::Telink() {
    memset(this->mesh_password, 0, 16);
    memset(this->name, 0, 16);
}

void Telink::set_mesh_name(const std::string& mesh_name) {
    memset(this->name, 0, 16);
    strncpy((char*)this->name, mesh_name.c_str(), 16);
}

void Telink::set_mesh_password(const std::string& mesh_password) {
    memset(this->mesh_password, 0, 16);
    strncpy((char*)this->mesh_password, mesh_password.c_str(), 16);
}

void Telink::setup() {
    memcpy(this->mac, this->parent()->get_remote_bda(), 6);
    reverse_len(this->reversed_mac, this->mac, 6);
    this->publish_connected(false);
}

void Telink::dump_config() {
    ESP_LOGCONFIG(TAG, "Telink:");
    ESP_LOGCONFIG(TAG, "  Mesh name: %.16s", (const char*)this->name);
#ifdef USE_BINARY_SENSOR
    LOG_BINARY_SENSOR("  ", "Connected", this->connected_sensor);
#endif
}

void Telink::publish_connected(bool connected) {
#ifdef USE_BINARY_SENSOR
    if (this->connected_sensor != nullptr) {
        this->connected_sensor->publish_state(connected);
    }
#endif
}

void Telink::set_rgb(uint8_t red, uint8_t green, uint8_t blue) {
    this->light_red = red;
    this->light_green = green;
    this->light_blue = blue;
    this->schedule_light_update();
}

void Telink::set_laser(uint8_t laser) {
    this->light_laser = laser;
    this->schedule_light_update();
}

void Telink::set_motor(uint8_t motor) {
    this->light_motor = motor;
    this->schedule_light_update();
}

void Telink::set_breathe(bool breathe) {
    this->light_breathe = breathe;
    this->schedule_light_update();
}

void Telink::schedule_light_update() {
    // Coalesce changes from multiple entities into a single BLE command
    this->set_timeout("light_update", 100, [this]() { this->send_light_update(); });
}

void Telink::gattc_event_handler(esp_gattc_cb_event_t event, esp_gatt_if_t gattc_if, esp_ble_gattc_cb_param_t* param) {
    switch (event) {
        case ESP_GATTC_SEARCH_CMPL_EVT: {
            const auto service_uuid = esphome::esp32_ble::ESPBTUUID::from_raw(TELINK_SERVICE_UUID);
            auto* notify_chr = this->parent()->get_characteristic(service_uuid, esphome::esp32_ble::ESPBTUUID::from_raw(TELINK_NOTIFY_UUID));
            auto* command_chr = this->parent()->get_characteristic(service_uuid, esphome::esp32_ble::ESPBTUUID::from_raw(TELINK_COMMAND_UUID));
            auto* pairing_chr = this->parent()->get_characteristic(service_uuid, esphome::esp32_ble::ESPBTUUID::from_raw(TELINK_PAIRING_UUID));
            if (notify_chr == nullptr || command_chr == nullptr || pairing_chr == nullptr) {
                ESP_LOGW(TAG, "Telink characteristics not found (notify=%d, command=%d, pairing=%d)",
                        notify_chr != nullptr, command_chr != nullptr, pairing_chr != nullptr);
                // Nothing to wait for, let the client release its services
                this->node_state = esphome::esp32_ble_tracker::ClientState::ESTABLISHED;
                break;
            }

            this->notify_handle = notify_chr->handle;
            this->command_handle = command_chr->handle;
            this->pairing_handle = pairing_chr->handle;
            this->notify_write_type = pick_write_type(notify_chr->properties);
            this->command_write_type = pick_write_type(command_chr->properties);
            this->pairing_write_type = pick_write_type(pairing_chr->properties);

            // Node goes ESTABLISHED on ESP_GATTC_REG_FOR_NOTIFY_EVT, as the client still needs its services until then
            const auto status = this->parent()->register_for_notify(this->notify_handle);
            if (status) {
                ESP_LOGW(TAG, "register_for_notify failed, status=%d", status);
                this->node_state = esphome::esp32_ble_tracker::ClientState::ESTABLISHED;
            }

            this->send_pairing_request();
            break;
        }
        case ESP_GATTC_REG_FOR_NOTIFY_EVT: {
            if (param->reg_for_notify.handle != this->notify_handle) {
                break;
            }
            if (param->reg_for_notify.status != ESP_GATT_OK) {
                ESP_LOGW(TAG, "Error registering for notifications, status=%d", param->reg_for_notify.status);
            }
            this->node_state = esphome::esp32_ble_tracker::ClientState::ESTABLISHED;
            break;
        }
        case ESP_GATTC_WRITE_CHAR_EVT: {
            if (param->write.conn_id != this->parent()->get_conn_id() || param->write.handle != this->pairing_handle || this->is_paired) {
                break;
            }
            if (param->write.status != ESP_GATT_OK) {
                ESP_LOGW(TAG, "Error writing pairing request, status=%d", param->write.status);
                break;
            }
            // Only read the pairing response once the device has the request, it will not answer reads before that
            const auto status = esp_ble_gattc_read_char(this->parent()->get_gattc_if(), this->parent()->get_conn_id(),
                    this->pairing_handle, ESP_GATT_AUTH_REQ_NONE);
            if (status) {
                ESP_LOGW(TAG, "Error sending pairing read request, status=%d", status);
            }
            break;
        }
        case ESP_GATTC_READ_CHAR_EVT: {
            if (param->read.conn_id != this->parent()->get_conn_id() || param->read.handle != this->pairing_handle) {
                break;
            }
            if (param->read.status != ESP_GATT_OK) {
                ESP_LOGW(TAG, "Error reading pairing response, status=%d", param->read.status);
                break;
            }
            if (!this->handle_pairing_data(param->read.value, param->read.value_len)) {
                break;
            }
            const uint8_t enable_notify = 0x01;
            this->write_char(this->notify_handle, this->notify_write_type, &enable_notify, 1);
            this->send_command(COMMAND_FIND_MESH, NULL, 0, MESH_ADDRESS_BROADCAST);
            ESP_LOGI(TAG, "Mesh find command sent!");
            break;
        }
        case ESP_GATTC_NOTIFY_EVT: {
            if (param->notify.conn_id != this->parent()->get_conn_id() || param->notify.handle != this->notify_handle) {
                break;
            }
            this->handle_notify(param->notify.value, param->notify.value_len);
            break;
        }
        case ESP_GATTC_DISCONNECT_EVT:
        case ESP_GATTC_CLOSE_EVT: {
            this->notify_handle = 0;
            this->command_handle = 0;
            this->pairing_handle = 0;
            this->shutdown();
            break;
        }
        default:
            break;
    }
}

bool Telink::write_char(uint16_t handle, esp_gatt_write_type_t write_type, const uint8_t* data, uint16_t len) {
    if (handle == 0) {
        ESP_LOGW(TAG, "Cannot write, not connected");
        return false;
    }
    const auto status = esp_ble_gattc_write_char(this->parent()->get_gattc_if(), this->parent()->get_conn_id(), handle,
            len, const_cast<uint8_t*>(data), write_type, ESP_GATT_AUTH_REQ_NONE);
    if (status) {
        ESP_LOGW(TAG, "Error writing to handle %d, status=%d", handle, status);
        return false;
    }
    return true;
}

void Telink::handle_notify(const uint8_t* payload, uint16_t payload_len) {
    if (!this->is_paired) {
        ESP_LOGW(TAG, "Got notify when not paired!");
        return;
    }

    if (payload_len > 32) {
        ESP_LOGW(TAG, "Got notify longer than 32 bytes!");
        return;
    }
    if (payload_len < 10) {
        ESP_LOGW(TAG, "Got notify shorter than 10 bytes!");
        return;
    }

    uint8_t ivm[8];
    this->make_ivs(ivm, payload);

    uint8_t dst[32];
    if (telink_aes_ivm_decrypt(dst, this->session_key, ivm, payload, payload_len, PLAIN_HEADER_LEN_NOTIFY)) {
        ESP_LOGW(TAG, "Got notify decrypt error!");
        return;
    }

    const uint16_t old_mesh_address = this->mesh_address;
    this->vendor_id = dst[8] | (dst[9] << 8);
    this->mesh_address = dst[3] | (dst[4] << 8);

    if (old_mesh_address != this->mesh_address || this->mesh_address == 0) {
        ESP_LOGI(TAG, "New mesh found (M=%04x, V=%04x)", this->mesh_address, this->vendor_id);
        this->schedule_light_update();
    }
}

bool Telink::handle_pairing_data(const uint8_t* payload, uint16_t payload_len) {
    if (payload_len < 17 || payload[0] != BLE_GATT_OP_PAIR_ENC_RSP) {
        ESP_LOGW(TAG, "Invalid pairing response");
        return false;
    }

    uint8_t device_random[16];
    uint8_t device_check[8];
    memset(device_random, 0, 16);
    for (int i = 0; i < 8; i++) {
        device_random[i] = payload[i + 1];
        device_check[i] = payload[i + 1 + 8];
    }

    uint8_t mesh_xor[16];
    bytes_xor_16(mesh_xor, this->name, this->mesh_password);

    uint8_t encrypt_check[16];
    telink_aes_att_encrypt(encrypt_check, device_random, mesh_xor);
    if (memcmp(encrypt_check, device_check, 8)) {
        ESP_LOGW(TAG, "Invalid pairing encrypt_check");
        return false;
    }

    uint8_t session_key_base[16];
    memcpy(session_key_base, login_random, 8);
    memcpy(session_key_base + 8, device_random, 8);

    telink_aes_att_encrypt(this->session_key, mesh_xor, session_key_base);

    ESP_LOGI(TAG, "Session key derived OK");

    this->vendor_id = 0x0211;

    this->is_paired = true;
    this->publish_connected(true);
    return true;
}

void Telink::shutdown() {
    if (this->is_paired) {
        ESP_LOGW(TAG, "Disconnected");
    }
    this->is_paired = false;
    this->mesh_address = 0;
    this->publish_connected(false);
}

void Telink::send_pairing_request() {
    for (int i = 0; i < 8; i++) {
        this->login_random[i] = random_uint32() & 0xFF;
    }

    uint8_t mesh_xor[16];
    bytes_xor_16(mesh_xor, this->name, this->mesh_password);

    uint8_t login_random[16];
    memset(login_random, 0, 16);
    memcpy(login_random, this->login_random, 8);

    uint8_t encrypted_login_packet[16];
    telink_aes_att_encrypt(encrypted_login_packet, login_random, mesh_xor);

    uint8_t full_login_packet[17];
    full_login_packet[0] = BLE_GATT_OP_PAIR_ENC_REQ;
    memcpy(full_login_packet + 1, login_random, 8);
    memcpy(full_login_packet + 1 + 8, encrypted_login_packet, 8);

    if (this->write_char(this->pairing_handle, this->pairing_write_type, full_login_packet, sizeof(full_login_packet))) {
        ESP_LOGI(TAG, "Pairing request sent");
    }
}

void Telink::send_command(const uint8_t command, const uint8_t* payload, const int payload_len, uint16_t mesh_address) {
    if (!this->is_paired) {
        ESP_LOGW(TAG, "Got command when not paired!");
        return;
    }

    if (payload_len > COMMAND_MAX_PAYLOAD) {
        ESP_LOGW(TAG, "payload must be at most 10 bytes");
        return;
    }

    if (mesh_address == 0) {
        mesh_address = this->mesh_address;
    }

    const uint32_t sequence_number = this->sequence_number++;

    uint8_t full_command_packet[COMMAND_FULL_LEN];
    memset(full_command_packet, 0, COMMAND_FULL_LEN);

    full_command_packet[0] = sequence_number & 0xFF;
    full_command_packet[1] = (sequence_number >> 8) & 0xFF;
    full_command_packet[2] = (sequence_number >> 16) & 0xFF;

    //full_command_packet[3] = 0;
    //full_command_packet[4] = 0;
    full_command_packet[5] = mesh_address & 0xFF;
    full_command_packet[6] = (mesh_address >> 8) & 0xFF;

    full_command_packet[7] = command | 0xC0;

    full_command_packet[8] = this->vendor_id & 0xFF;
    full_command_packet[9] = (this->vendor_id >> 8) & 0xFF;

    if (payload_len > 0) {
        memcpy(full_command_packet + COMMAND_BASE_LEN, payload, payload_len);
    }

    uint8_t ivm[8];
    this->make_ivm(ivm, sequence_number);

    uint8_t full_encrypted_packet[COMMAND_FULL_LEN];
    telink_aes_ivm_encrypt(full_encrypted_packet, this->session_key, ivm, full_command_packet, COMMAND_FULL_LEN, PLAIN_HEADER_LEN_COMMAND);

    this->write_char(this->command_handle, this->command_write_type, full_encrypted_packet, COMMAND_FULL_LEN);
}

void Telink::send_light_update() {
    if (!this->is_paired) {
        // Sent once the mesh is found after pairing
        return;
    }

    uint8_t set_light_data[8];
    set_light_data[0] = LIGHT_SET_DIRECT;
    set_light_data[1] = this->light_red;
    set_light_data[2] = this->light_green;
    set_light_data[3] = this->light_blue;
    set_light_data[4] = this->light_laser;
    set_light_data[5] = this->light_motor;
    set_light_data[6] = this->light_brightness;
    set_light_data[7] = this->light_breathe ? 1 : 0;

    ESP_LOGI(TAG, "RGB(%d,%d,%d), Laser(%d), Motor(%d), Brightness(%d), Breathe(%d)",
            this->light_red, this->light_green, this->light_blue,
            this->light_laser, this->light_motor, this->light_brightness,
            this->light_breathe ? 1 : 0);

    this->send_command(COMMAND_LIGHT_CONTROL, set_light_data, 8);
}

void Telink::make_ivm(uint8_t* ivm, const uint32_t sequence_number) {
    memcpy(ivm, this->reversed_mac, 4);
    ivm[4] = 1;
    ivm[5] = sequence_number & 0xFF;
    ivm[6] = (sequence_number >> 8) & 0xFF;
    ivm[7] = (sequence_number >> 16) & 0xFF;
}

void Telink::make_ivs(uint8_t* ivm, const uint8_t* payload) {
    memcpy(ivm, this->reversed_mac, 3);
    memcpy(ivm + 3, payload, 5);
}

}
}
