from typing import Any

import esphome.codegen as cg
import esphome.config_validation as cv
from esphome.components import usb_host
from esphome.components.esp32 import VARIANT_ESP32P4, only_on_variant
from esphome.const import CONF_ID

DEPENDENCIES = ["usb_host"]
MULTI_CONF = True

CONF_STREAMDECK_ID = "streamdeck_id"

ELGATO_VID = 0x0FD9
# Image reports are 1024 bytes and go out through the shared usb_host transfer slots
REPORT_SIZE = 1024

streamdeck_ns = cg.esphome_ns.namespace("streamdeck")
StreamDeck = streamdeck_ns.class_("StreamDeck", usb_host.USBClient)
StreamDeckLvglInput = streamdeck_ns.class_("StreamDeckLvglInput", cg.Component)
LvglComponent = cg.esphome_ns.namespace("lvgl").class_("LvglComponent", cg.PollingComponent)

CONF_LVGL = "lvgl"
CONF_LVGL_ID = "lvgl_id"
CONF_LONG_PRESS_TIME = "long_press_time"
CONF_LONG_PRESS_REPEAT_TIME = "long_press_repeat_time"

# Held keys show up in LVGL as touches in the middle of each key, so buttons get their
# press, click and long press events as if the deck were a touchscreen. Unlike a
# touchscreen, each held key is its own touch, so keys can be held together.
LVGL_SCHEMA = cv.Schema({
    cv.GenerateID(): cv.declare_id(StreamDeckLvglInput),
    cv.GenerateID(CONF_LVGL_ID): cv.use_id(LvglComponent),
    cv.Optional(CONF_LONG_PRESS_TIME, default="400ms"): cv.All(
        cv.positive_time_period_milliseconds, cv.Range(max=cv.TimePeriod(milliseconds=65535))),
    cv.Optional(CONF_LONG_PRESS_REPEAT_TIME, default="100ms"): cv.All(
        cv.positive_time_period_milliseconds, cv.Range(max=cv.TimePeriod(milliseconds=65535))),
})


def _request_fifo(config: dict[str, Any]) -> dict[str, Any]:
    # The XL's interrupt endpoints take 1024-byte packets both ways; ESP-IDF's default
    # FIFO split caps periodic OUT packets at 512 bytes, so usb_host has to size it
    usb_host.request_periodic_fifo(in_bytes=REPORT_SIZE, out_bytes=REPORT_SIZE)
    return config


# The hub works out the layout from the PID at runtime; pid 0 takes any supported deck
CONFIG_SCHEMA = cv.All(
    cv.COMPONENT_SCHEMA.extend({
        cv.GenerateID(): cv.declare_id(StreamDeck),
        cv.Optional(usb_host.CONF_VID, default=ELGATO_VID): cv.hex_uint16_t,
        cv.Optional(usb_host.CONF_PID, default=0): cv.hex_uint16_t,
        cv.Optional(CONF_LVGL): LVGL_SCHEMA,
    }),
    # The display platform relies on the P4's hardware JPEG encoder
    only_on_variant(supported=[VARIANT_ESP32P4]),
    _request_fifo,
)

STREAMDECK_CHILD_SCHEMA = cv.Schema({
    cv.GenerateID(CONF_STREAMDECK_ID): cv.use_id(StreamDeck),
})


def _final_validate(config: dict[str, Any]) -> dict[str, Any]:
    if usb_host.get_max_packet_size() < REPORT_SIZE:
        raise cv.Invalid(
            f"streamdeck needs usb_host: {usb_host.CONF_MAX_PACKET_SIZE}: {REPORT_SIZE} "
            "(transfer buffers must hold a whole image report)"
        )
    return config


FINAL_VALIDATE_SCHEMA = _final_validate


async def to_code(config: dict[str, Any]) -> None:
    var = await usb_host.register_usb_client(config)
    if lvgl_config := config.get(CONF_LVGL):
        lvgl = await cg.get_variable(lvgl_config[CONF_LVGL_ID])
        input_var = cg.new_Pvariable(
            lvgl_config[CONF_ID],
            lvgl,
            lvgl_config[CONF_LONG_PRESS_TIME].total_milliseconds,
            lvgl_config[CONF_LONG_PRESS_REPEAT_TIME].total_milliseconds,
        )
        await cg.register_component(input_var, lvgl_config)
        cg.add(input_var.set_parent(var))
