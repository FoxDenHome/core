/*
 * USB rescue: a stick sometimes comes up wedged after a restart. Its port
 * resets fine, then it never answers a control transfer. The USB host
 * library enumerates one device at a time, with no timeout, so the wedged
 * stick also keeps every other port from being enumerated.
 *
 * Every few seconds this asks the hub for its ports' status. A port that is
 * enabled, with no device enumerated on it, for several checks in a row is
 * stuck in enumeration: disabling it makes the library give up on it and go
 * on with the other ports. A port with a device connected that stays
 * disabled is one the library gave up on. Either way the stick needs its
 * power cut, which the firmware can't do (the hub's power isn't switched):
 * td_usb_power_cycle_wanted() then says so, and tinyden stops answering
 * pings, so a switch that power-cycles PoE devices that don't answer pings
 * will do it.
 */
#include <stdbool.h>
#include <string.h>

#include "esp_heap_caps.h"
#include "esp_log.h"
#include "esp_timer.h"
#include "freertos/FreeRTOS.h"
#include "freertos/idf_additions.h"
#include "freertos/task.h"
#include "sdkconfig.h"
#include "usb/usb_host.h"

#include "tinyden.h"

static const char *TAG = "usb_rescue";

#define CHECK_MS 5000
#define STUCK_CHECKS 3                     /* enabled with no device: about 15 s */
#define GIVEN_UP_US (30 * 1000000LL)       /* connected, never enabled */
#define MAX_PORTS 8

#define PORT_CONNECTION 0x0001
#define PORT_ENABLE 0x0002

static usb_host_client_handle_t s_client;
static volatile bool s_done;
static volatile usb_transfer_status_t s_status;
static int s_wedged;            /* ports found wedged since power-on */
static bool s_wedged_port[MAX_PORTS + 1];

static void client_cb(const usb_host_client_event_msg_t *msg, void *arg) {}

static void xfer_cb(usb_transfer_t *t)
{
    s_status = t->status;
    s_done = true;
}

/* A hub class control request; returns true if it completed. */
static bool hub_request(usb_device_handle_t hub, usb_transfer_t *t, uint8_t type, uint8_t req, uint16_t value,
                        uint16_t index, uint16_t len)
{
    usb_setup_packet_t *s = (usb_setup_packet_t *)t->data_buffer;
    s->bmRequestType = type;
    s->bRequest = req;
    s->wValue = value;
    s->wIndex = index;
    s->wLength = len;
    t->num_bytes = sizeof(usb_setup_packet_t) + len;
    t->device_handle = hub;
    t->bEndpointAddress = 0;
    t->callback = xfer_cb;
    t->timeout_ms = 1000;
    s_done = false;
    if (usb_host_transfer_submit_control(s_client, t) != ESP_OK) {
        return false;
    }
    for (int i = 0; i < 150 && !s_done; i++) {
        usb_host_client_handle_events(s_client, pdMS_TO_TICKS(10));
    }
    return s_done && s_status == USB_TRANSFER_STATUS_COMPLETED;
}

/* The hub: the hub class device on the root port. */
static bool open_hub(usb_device_handle_t *hub)
{
    uint8_t addrs[8];
    int n = 0;
    if (usb_host_device_addr_list_fill(sizeof(addrs), addrs, &n) != ESP_OK) {
        return false;
    }
    for (int i = 0; i < n; i++) {
        usb_device_handle_t d;
        if (usb_host_device_open(s_client, addrs[i], &d) != ESP_OK) {
            continue;
        }
        const usb_device_desc_t *desc;
        usb_device_info_t info;
        if (usb_host_get_device_descriptor(d, &desc) == ESP_OK && desc->bDeviceClass == USB_CLASS_HUB &&
            usb_host_device_info(d, &info) == ESP_OK && info.parent.port_num == 0) {
            *hub = d;
            return true;
        }
        usb_host_device_close(s_client, d);
    }
    return false;
}

/* Which hub ports have an enumerated device, as a bit mask. */
static uint32_t ports_in_use(void)
{
    uint8_t addrs[8];
    int n = 0;
    uint32_t mask = 0;
    usb_host_device_addr_list_fill(sizeof(addrs), addrs, &n);
    for (int i = 0; i < n; i++) {
        usb_device_handle_t d;
        usb_device_info_t info;
        if (usb_host_device_open(s_client, addrs[i], &d) != ESP_OK) {
            continue;
        }
        /* port_num is the hub port; 0 is the root port, where the hub is */
        if (usb_host_device_info(d, &info) == ESP_OK && info.parent.port_num > 0 && info.parent.port_num <= MAX_PORTS) {
            mask |= 1u << info.parent.port_num;
        }
        usb_host_device_close(s_client, d);
    }
    return mask;
}

static void rescue_task(void *arg)
{
    usb_transfer_t *t;
    ESP_ERROR_CHECK(usb_host_transfer_alloc(64, 0, &t));
    uint8_t *data = t->data_buffer + sizeof(usb_setup_packet_t);
    int nports = 0;
    int stuck[MAX_PORTS + 1] = {0};
    int64_t given_up_since[MAX_PORTS + 1] = {0};
    for (;;) {
        vTaskDelay(pdMS_TO_TICKS(CHECK_MS));
        usb_device_handle_t hub;
        if (!open_hub(&hub)) {
            continue;
        }
        if (!nports && hub_request(hub, t, 0xA0, 0x06, 0x2900, 0, 8)) { /* GET_DESCRIPTOR (hub) */
            nports = data[2] < MAX_PORTS ? data[2] : MAX_PORTS;
        }
        uint32_t used = ports_in_use();
        int64_t now = esp_timer_get_time();
        for (int p = 1; p <= nports; p++) {
            if (!hub_request(hub, t, 0xA3, 0x00, 0, p, 4)) { /* GET_STATUS (port) */
                continue;
            }
            uint16_t st = data[0] | (data[1] << 8);
            bool connected = st & PORT_CONNECTION, enabled = st & PORT_ENABLE, has_dev = used & (1u << p);
            if (!connected || has_dev) {
                if (s_wedged_port[p]) {
                    ESP_LOGI(TAG, "port %d: %s", p, connected ? "device enumerated" : "device gone");
                }
                s_wedged_port[p] = false;
                stuck[p] = 0;
                given_up_since[p] = 0;
                continue;
            }
            if (enabled) {
                given_up_since[p] = 0;
                if (++stuck[p] >= STUCK_CHECKS) {
                    ESP_LOGE(TAG, "port %d: device never finished enumerating (status 0x%04x); disabling the port "
                             "so the others are enumerated. It needs a power cycle.", p, st);
                    hub_request(hub, t, 0x23, 0x01, 1, p, 0); /* CLEAR_FEATURE PORT_ENABLE */
                    stuck[p] = 0;
                    if (!s_wedged_port[p]) {
                        s_wedged_port[p] = true;
                        s_wedged++;
                    }
                }
            } else {
                stuck[p] = 0;
                if (!given_up_since[p]) {
                    given_up_since[p] = now;
                } else if (now - given_up_since[p] >= GIVEN_UP_US && !s_wedged_port[p]) {
                    ESP_LOGE(TAG, "port %d: device connected but never enabled (status 0x%04x). It needs a power "
                             "cycle.", p, st);
                    s_wedged_port[p] = true;
                    s_wedged++;
                }
            }
        }
        usb_host_device_close(s_client, hub);
        td_eth_set_ping_replies(!td_usb_power_cycle_wanted());
    }
}

int td_usb_ports_wedged(void)
{
    int n = 0;
    for (int p = 1; p <= MAX_PORTS; p++) {
        n += s_wedged_port[p];
    }
    return n;
}

int td_usb_ports_wedged_total(void)
{
    return s_wedged;
}

bool td_usb_power_cycle_wanted(void)
{
    return td_usb_ports_wedged() > 0 || td_storage_no_sticks_timed_out();
}

void td_usb_rescue_start(void)
{
    const usb_host_client_config_t cfg = {
        .is_synchronous = false,
        .max_num_event_msg = 5,
        .async = {.client_event_callback = client_cb, .callback_arg = NULL},
    };
    ESP_ERROR_CHECK(usb_host_client_register(&cfg, &s_client));
    /* Stack in PSRAM: it never writes flash. */
    xTaskCreateWithCaps(rescue_task, "usb_rescue", 4096, NULL, 3, NULL, MALLOC_CAP_SPIRAM | MALLOC_CAP_8BIT);
}
