from typing import Any

import esphome.codegen as cg
from esphome.components import sensor
from esphome.const import (
    DEVICE_CLASS_DISTANCE,
    STATE_CLASS_MEASUREMENT,
    UNIT_MILLIMETER,
)

from . import CONF_UPLIFT_ID, UPLIFT_CHILD_SCHEMA

DEPENDENCIES = ["uplift"]

CONFIG_SCHEMA = sensor.sensor_schema(
    unit_of_measurement=UNIT_MILLIMETER,
    accuracy_decimals=0,
    device_class=DEVICE_CLASS_DISTANCE,
    state_class=STATE_CLASS_MEASUREMENT,
).extend(UPLIFT_CHILD_SCHEMA)

async def to_code(config: dict[str, Any]) -> None:
    parent = await cg.get_variable(config[CONF_UPLIFT_ID])
    var = await sensor.new_sensor(config)
    cg.add(parent.set_height_sensor(var))
