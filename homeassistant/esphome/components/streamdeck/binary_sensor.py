from typing import Any

import esphome.codegen as cg
import esphome.config_validation as cv
from esphome.components import binary_sensor
from esphome.const import CONF_KEY

from . import CONF_STREAMDECK_ID, STREAMDECK_CHILD_SCHEMA

DEPENDENCIES = ["streamdeck"]

# Keys count left to right, then top to bottom: on the XL, 0-7 is the top row
CONFIG_SCHEMA = binary_sensor.binary_sensor_schema().extend({
    cv.Required(CONF_KEY): cv.int_range(min=0, max=31),
}).extend(STREAMDECK_CHILD_SCHEMA)

async def to_code(config: dict[str, Any]) -> None:
    parent = await cg.get_variable(config[CONF_STREAMDECK_ID])
    var = await binary_sensor.new_binary_sensor(config)
    cg.add(parent.set_key_sensor(config[CONF_KEY], var))
