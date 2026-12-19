from typing import Any

import esphome.codegen as cg
import esphome.config_validation as cv
from esphome.components import light
from esphome.const import CONF_DEFAULT_TRANSITION_LENGTH, CONF_OUTPUT_ID

from .. import CONF_TELINK_ID, TELINK_CHILD_SCHEMA, telink_ns

DEPENDENCIES = ["telink"]

TelinkRGBLight = telink_ns.class_("TelinkRGBLight", light.LightOutput)
TelinkLaserLight = telink_ns.class_("TelinkLaserLight", light.LightOutput)

TYPE_RGB = "rgb"
TYPE_LASER = "laser"

# Every change is a BLE write, so transitions are off unless asked for
NO_TRANSITION_SCHEMA = cv.Schema({
    cv.Optional(CONF_DEFAULT_TRANSITION_LENGTH, default="0s"): cv.positive_time_period_milliseconds,
})

CONFIG_SCHEMA = cv.typed_schema(
    {
        TYPE_RGB: light.light_schema(
            TelinkRGBLight,
            light.LightType.RGB,
            default_restore_mode="RESTORE_DEFAULT_ON",
        ).extend(NO_TRANSITION_SCHEMA).extend(TELINK_CHILD_SCHEMA),
        TYPE_LASER: light.light_schema(
            TelinkLaserLight,
            light.LightType.BRIGHTNESS_ONLY,
            default_restore_mode="RESTORE_DEFAULT_ON",
        ).extend(NO_TRANSITION_SCHEMA).extend(TELINK_CHILD_SCHEMA),
    },
    lower=True,
)

async def to_code(config: dict[str, Any]) -> None:
    parent = await cg.get_variable(config[CONF_TELINK_ID])
    var = cg.new_Pvariable(config[CONF_OUTPUT_ID])
    await light.register_light(var, config)
    cg.add(var.set_parent(parent))
