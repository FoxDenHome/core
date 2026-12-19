from typing import Any

import esphome.codegen as cg
import esphome.config_validation as cv
from esphome.components import display
from esphome.components.const import BYTE_ORDER_LITTLE
from esphome.components.display import CONF_SHOW_TEST_CARD
from esphome.const import (
    CONF_AUTO_CLEAR_ENABLED,
    CONF_ID,
    CONF_LAMBDA,
    CONF_MODEL,
    CONF_PAGES,
)

from .. import CONF_STREAMDECK_ID, STREAMDECK_CHILD_SCHEMA, streamdeck_ns

DEPENDENCIES = ["streamdeck"]

CONF_JPEG_QUALITY = "jpeg_quality"

StreamDeckDisplay = streamdeck_ns.class_("StreamDeckDisplay", display.Display)

# columns, rows, key pixels
MODELS = {
    "xl": (8, 4, 96),
    "mk2": (5, 3, 72),
}


def _add_metadata(config: dict[str, Any]) -> dict[str, Any]:
    columns, rows, pixels = MODELS[config[CONF_MODEL]]
    display.add_metadata(
        config[CONF_ID],
        columns * pixels,
        rows * pixels,
        # LVGL then hands over native RGB565, which goes straight into the canvas
        byte_order=BYTE_ORDER_LITTLE,
        has_writer=CONF_LAMBDA in config
        or CONF_PAGES in config
        or config.get(CONF_AUTO_CLEAR_ENABLED) is True
        or config.get(CONF_SHOW_TEST_CARD) is True,
    )
    return config


# The canvas is the keys side by side without gaps, key 0 top left
CONFIG_SCHEMA = cv.All(
    display.FULL_DISPLAY_SCHEMA.extend({
        cv.GenerateID(): cv.declare_id(StreamDeckDisplay),
        cv.Optional(CONF_MODEL, default="xl"): cv.one_of(*MODELS, lower=True),
        cv.Optional(CONF_JPEG_QUALITY, default=90): cv.int_range(min=1, max=100),
    }).extend(STREAMDECK_CHILD_SCHEMA),
    _add_metadata,
)

async def to_code(config: dict[str, Any]) -> None:
    parent = await cg.get_variable(config[CONF_STREAMDECK_ID])
    var = cg.new_Pvariable(config[CONF_ID])
    await display.register_display(var, config)
    cg.add(var.set_parent(parent))
    columns, rows, pixels = MODELS[config[CONF_MODEL]]
    cg.add(var.set_layout(columns, rows, pixels))
    cg.add(var.set_jpeg_quality(config[CONF_JPEG_QUALITY]))

    if CONF_LAMBDA in config:
        lambda_ = await cg.process_lambda(
            config[CONF_LAMBDA], [(display.DisplayRef, "it")], return_type=cg.void
        )
        # process_lambda only returns None for None, and a validated lambda is never None
        assert lambda_ is not None
        cg.add(var.set_writer(lambda_))
