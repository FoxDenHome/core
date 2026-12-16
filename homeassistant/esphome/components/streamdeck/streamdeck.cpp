#include "streamdeck.h"
#include "esphome/core/hal.h"
#include "esphome/core/log.h"

#include <algorithm>
#include <cstring>

namespace esphome {
namespace streamdeck {

using esphome::usb_host::TransferStatus;

static const char* const TAG = "streamdeck";

static const StreamDeckModel MODELS[] = {
    {0x006C, "Stream Deck XL", 8, 4, 96},
    {0x008F, "Stream Deck XL v2", 8, 4, 96},
    {0x006D, "Stream Deck (v2)", 5, 3, 72},
    {0x0080, "Stream Deck MK.2", 5, 3, 72},
};

static constexpr uint8_t HID_SET_REPORT = 0x09;
static constexpr uint16_t HID_REPORT_TYPE_FEATURE = 0x0300;
static constexpr uint8_t SET_REPORT_REQUEST_TYPE =
    usb_host::USB_DIR_OUT | usb_host::USB_TYPE_CLASS | usb_host::USB_RECIP_INTERFACE;
static constexpr size_t FEATURE_REPORT_SIZE = 32;

static constexpr uint8_t INPUT_REPORT_ID = 0x01;
static constexpr size_t KEY_STATE_OFFSET = 4;
static constexpr uint8_t IMAGE_REPORT_ID = 0x02;
static constexpr uint8_t IMAGE_COMMAND = 0x07;
static constexpr size_t IMAGE_HEADER_SIZE = 8;
static constexpr size_t IMAGE_PAYLOAD_SIZE = REPORT_SIZE - IMAGE_HEADER_SIZE;

static const uint8_t CMD_RESET[] = {0x03, 0x02};
static const uint8_t CMD_BRIGHTNESS = 0x08;

// Input reports are 512 bytes on these decks
static constexpr uint16_t INPUT_REPORT_SIZE = 512;
static constexpr uint32_t READ_RETRY_MS = 100;
// Leaves usb_host transfer slots free for the key reader and feature reports
static constexpr uint8_t MAX_OUT_IN_FLIGHT = 4;
static constexpr uint32_t ERROR_LOG_INTERVAL_MS = 1000;

const StreamDeckModel* find_model(uint16_t pid) {
    for (const auto& model : MODELS) {
        if (model.pid == pid) {
            return &model;
        }
    }
    return nullptr;
}

// Late callbacks from transfers flushed on disconnect must not wrap the counter
static void decrement_in_flight(std::atomic<uint8_t>& counter) {
    uint8_t value = counter.load();
    while (value > 0 && !counter.compare_exchange_weak(value, value - 1)) {
    }
}

void StreamDeck::setup() {
    USBClient::setup();
    if (this->is_failed()) {
        return;
    }

    esphome::RAMAllocator<uint8_t> allocator;
    this->pending_data = allocator.allocate(MAX_KEYS * MAX_IMAGE_SIZE);
    this->send_data = allocator.allocate(MAX_IMAGE_SIZE);
    if (this->pending_data == nullptr || this->send_data == nullptr) {
        ESP_LOGE(TAG, "Failed to allocate image buffers");
        this->mark_failed();
    }
}

void StreamDeck::dump_config() {
    USBClient::dump_config();
    ESP_LOGCONFIG(TAG, "Stream Deck");
    if (this->model != nullptr) {
        ESP_LOGCONFIG(TAG, "  Connected: %s (%ux%u keys, %upx)", this->model->name, this->model->columns,
                      this->model->rows, this->model->key_pixels);
    } else {
        ESP_LOGCONFIG(TAG, "  Connected: no");
    }
}

void StreamDeck::on_connected() {
    const usb_device_desc_t* device_desc;
    if (usb_host_get_device_descriptor(this->device_handle_, &device_desc) != ESP_OK) {
        ESP_LOGE(TAG, "Failed to read device descriptor");
        this->disconnect();
        return;
    }
    this->model = find_model(device_desc->idProduct);
    if (this->model == nullptr) {
        ESP_LOGW(TAG, "Unsupported device PID %04X, ignoring it", device_desc->idProduct);
        this->disconnect();
        return;
    }
    this->key_count = this->model->columns * this->model->rows;

    const usb_config_desc_t* config_desc;
    if (usb_host_get_active_config_descriptor(this->device_handle_, &config_desc) != ESP_OK) {
        ESP_LOGE(TAG, "Failed to read config descriptor");
        this->disconnect();
        return;
    }

    this->in_ep = 0;
    this->out_ep = 0;
    int conf_offset = 0;
    for (uint8_t i = 0; i < config_desc->bNumInterfaces && this->out_ep == 0; i++) {
        const auto* intf = usb_parse_interface_descriptor(config_desc, i, 0, &conf_offset);
        if (intf == nullptr || intf->bInterfaceClass != USB_CLASS_HID) {
            continue;
        }
        for (uint8_t e = 0; e < intf->bNumEndpoints; e++) {
            int ep_offset = conf_offset;
            const auto* ep = usb_parse_endpoint_descriptor_by_index(intf, e, config_desc->wTotalLength, &ep_offset);
            if (ep == nullptr || (ep->bmAttributes & USB_BM_ATTRIBUTES_XFERTYPE_MASK) != USB_BM_ATTRIBUTES_XFER_INT) {
                continue;
            }
            if (USB_EP_DESC_GET_EP_DIR(ep)) {
                this->in_ep = ep->bEndpointAddress;
                // IN transfers must be a whole number of packets; read a full report per transfer
                const uint16_t mps = USB_EP_DESC_GET_MPS(ep);
                this->in_size = mps;
                while (this->in_size < INPUT_REPORT_SIZE && this->in_size + mps <= usb_host::USB_MAX_PACKET_SIZE) {
                    this->in_size += mps;
                }
            } else {
                this->out_ep = ep->bEndpointAddress;
            }
        }
        this->interface_number = intf->bInterfaceNumber;
    }
    if (this->in_ep == 0 || this->out_ep == 0) {
        ESP_LOGE(TAG, "No HID interface with interrupt IN and OUT endpoints");
        this->disconnect();
        return;
    }

    // Both have to use the interrupt endpoints: the deck NAKs output reports sent over the
    // control pipe forever, and GET_REPORT for keys returns garbage and then hangs too.
    if (usb_host_interface_claim(this->handle_, this->device_handle_, this->interface_number, 0) != ESP_OK) {
        ESP_LOGE(TAG, "Failed to claim interface %u", this->interface_number);
        this->disconnect();
        return;
    }
    this->interface_claimed = true;

    ESP_LOGI(TAG, "Connected %s (HID interface %u, IN %02X/%u, OUT %02X)", this->model->name,
             this->interface_number, this->in_ep, this->in_size, this->out_ep);

    // Clear whatever the deck was showing before the first images go out
    this->reset_done = false;
    if (!this->send_feature_report(CMD_RESET, sizeof(CMD_RESET), true)) {
        this->reset_done = true;
    }
}

void StreamDeck::on_disconnected() {
    if (this->interface_claimed) {
        for (uint8_t ep : {this->in_ep, this->out_ep}) {
            usb_host_endpoint_halt(this->device_handle_, ep);
            usb_host_endpoint_flush(this->device_handle_, ep);
        }
        usb_host_interface_release(this->handle_, this->device_handle_, this->interface_number);
        this->interface_claimed = false;
    }
    if (this->model != nullptr) {
        ESP_LOGI(TAG, "Disconnected %s", this->model->name);
    }
    this->model = nullptr;
    this->ready = false;
    this->reading = false;
    this->key_state = 0;
    this->sending = false;
    this->pending_mask = 0;
    USBClient::on_disconnected();
}

bool StreamDeck::send_feature_report(const uint8_t* data, size_t len, bool notify) {
    std::vector<uint8_t> report(FEATURE_REPORT_SIZE, 0);
    memcpy(report.data(), data, std::min(len, FEATURE_REPORT_SIZE));
    return this->control_transfer(
        SET_REPORT_REQUEST_TYPE, HID_SET_REPORT, HID_REPORT_TYPE_FEATURE | data[0], this->interface_number,
        [this, notify](const TransferStatus& status) {
            if (!status.success) {
                this->last_error = status.error_code;
                this->transfer_errors++;
            }
            if (notify) {
                this->reset_done = true;
            }
        },
        report);
}

void StreamDeck::set_brightness(uint8_t percent) {
    this->brightness = std::min<uint8_t>(percent, 100);
    this->brightness_dirty = true;
}

bool StreamDeck::set_key_image(uint8_t key, const uint8_t* jpeg, size_t len) {
    if (!this->ready || key >= this->key_count) {
        return false;
    }
    if (len > MAX_IMAGE_SIZE) {
        ESP_LOGW(TAG, "Image for key %u is %zu bytes, max is %zu", key, len, MAX_IMAGE_SIZE);
        return false;
    }
    memcpy(this->pending_data + key * MAX_IMAGE_SIZE, jpeg, len);
    this->pending_len[key] = len;
    this->pending_mask |= 1u << key;
    return true;
}

void StreamDeck::start_reading() {
    this->reading = this->transfer_in(
        this->in_ep, [this](const TransferStatus& status) { this->handle_input(status); }, this->in_size);
}

// Runs in the USB task and immediately queues the next read, so one is always outstanding
void StreamDeck::handle_input(const TransferStatus& status) {
    if (!status.success || !this->ready) {
        if (!status.success) {
            this->last_error = status.error_code;
            this->transfer_errors++;
        }
        this->reading = false;
        return;
    }
    if (status.data_len >= KEY_STATE_OFFSET + this->key_count && status.data[0] == INPUT_REPORT_ID) {
        uint32_t state = 0;
        for (size_t k = 0; k < this->key_count; k++) {
            if (status.data[KEY_STATE_OFFSET + k]) {
                state |= 1u << k;
            }
        }
        this->key_state = state;
    }
    this->start_reading();
}

void StreamDeck::publish_keys() {
    uint32_t state = this->model != nullptr ? this->key_state.load() : 0;
    if (state == this->published_key_state && this->keys_published) {
        return;
    }
#ifdef USE_BINARY_SENSOR
    for (size_t k = 0; k < MAX_KEYS; k++) {
        if (this->key_sensors[k] == nullptr) {
            continue;
        }
        bool pressed = state & (1u << k);
        bool was_pressed = this->published_key_state & (1u << k);
        if (!this->keys_published || pressed != was_pressed) {
            this->key_sensors[k]->publish_state(pressed);
        }
    }
#endif
    this->published_key_state = state;
    this->keys_published = true;
}

void StreamDeck::send_images() {
    for (;;) {
        if (!this->sending) {
            if (this->pending_mask == 0) {
                return;
            }
            // Round-robin so one key that keeps changing can't starve the others
            while (!(this->pending_mask & (1u << this->next_key))) {
                this->next_key = (this->next_key + 1) % MAX_KEYS;
            }
            this->send_key = this->next_key;
            this->next_key = (this->next_key + 1) % MAX_KEYS;
            this->send_len = this->pending_len[this->send_key];
            memcpy(this->send_data, this->pending_data + this->send_key * MAX_IMAGE_SIZE, this->send_len);
            this->pending_mask &= ~(1u << this->send_key);
            this->send_offset = 0;
            this->send_page = 0;
            this->sending = true;
        }

        if (this->out_in_flight >= MAX_OUT_IN_FLIGHT) {
            return;
        }

        uint8_t report[REPORT_SIZE];
        const size_t chunk = std::min(this->send_len - this->send_offset, IMAGE_PAYLOAD_SIZE);
        const bool last = this->send_offset + chunk >= this->send_len;
        report[0] = IMAGE_REPORT_ID;
        report[1] = IMAGE_COMMAND;
        report[2] = this->send_key;
        report[3] = last ? 1 : 0;
        report[4] = chunk & 0xFF;
        report[5] = chunk >> 8;
        report[6] = this->send_page & 0xFF;
        report[7] = this->send_page >> 8;
        memcpy(report + IMAGE_HEADER_SIZE, this->send_data + this->send_offset, chunk);
        memset(report + IMAGE_HEADER_SIZE + chunk, 0, IMAGE_PAYLOAD_SIZE - chunk);

        this->out_in_flight++;
        bool ok = this->transfer_out(
            this->out_ep,
            [this](const TransferStatus& status) {
                decrement_in_flight(this->out_in_flight);
                if (!status.success) {
                    this->last_error = status.error_code;
                    this->transfer_errors++;
                }
            },
            report, REPORT_SIZE);
        if (!ok) {
            // Out of transfer slots; retry this page next loop
            decrement_in_flight(this->out_in_flight);
            return;
        }

        this->send_offset += chunk;
        this->send_page++;
        if (last) {
            ESP_LOGV(TAG, "Sent key %u (%zu bytes, %u reports)", this->send_key, this->send_len, this->send_page);
            this->sending = false;
        }
    }
}

void StreamDeck::loop() {
    this->process_usb_events_();

    uint32_t now = esphome::millis();
    if (this->transfer_errors > 0 && now - this->last_error_log >= ERROR_LOG_INTERVAL_MS) {
        this->last_error_log = now;
        ESP_LOGW(TAG, "%u USB transfers failed, last status %u", this->transfer_errors.exchange(0),
                 this->last_error.load());
    }

    if (this->state_ == usb_host::USB_CLIENT_CONNECTED && this->model != nullptr && !this->ready && this->reset_done) {
        ESP_LOGI(TAG, "Deck ready");
        this->ready = true;
        this->generation++;
        this->out_in_flight = 0;
        this->sending = false;
        this->pending_mask = 0;
        this->brightness_dirty = true;
    }

    this->publish_keys();

    if (!this->ready) {
        return;
    }

    if (this->brightness_dirty) {
        uint8_t report[] = {0x03, CMD_BRIGHTNESS, this->brightness};
        if (this->send_feature_report(report, sizeof(report), false)) {
            this->brightness_dirty = false;
        }
    }

    if (!this->reading && now - this->last_read_attempt >= READ_RETRY_MS) {
        this->last_read_attempt = now;
        this->start_reading();
    }

    this->send_images();
}

}
}
