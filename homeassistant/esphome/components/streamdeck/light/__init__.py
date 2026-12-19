from typing import Any

import esphome.codegen as cg
import esphome.config_validation as cv
from esphome.components import light
from esphome.const import CONF_DEFAULT_TRANSITION_LENGTH, CONF_OUTPUT_ID

from .. import CONF_STREAMDECK_ID, STREAMDECK_CHILD_SCHEMA, streamdeck_ns

DEPENDENCIES = ["streamdeck"]

StreamDeckBacklight = streamdeck_ns.class_("StreamDeckBacklight", light.LightOutput)

# Each step is a USB feature report, so no transitions unless asked for
CONFIG_SCHEMA = light.light_schema(
    StreamDeckBacklight,
    light.LightType.BRIGHTNESS_ONLY,
    default_restore_mode="RESTORE_DEFAULT_ON",
).extend({
    cv.Optional(CONF_DEFAULT_TRANSITION_LENGTH, default="0s"): cv.positive_time_period_milliseconds,
}).extend(STREAMDECK_CHILD_SCHEMA)

async def to_code(config: dict[str, Any]) -> None:
    parent = await cg.get_variable(config[CONF_STREAMDECK_ID])
    var = cg.new_Pvariable(config[CONF_OUTPUT_ID])
    await light.register_light(var, config)
    cg.add(var.set_parent(parent))
