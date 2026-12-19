from typing import Any

import esphome.codegen as cg
from esphome.components import binary_sensor
from esphome.const import DEVICE_CLASS_CONNECTIVITY, ENTITY_CATEGORY_DIAGNOSTIC

from . import CONF_TELINK_ID, TELINK_CHILD_SCHEMA

DEPENDENCIES = ["telink"]

CONFIG_SCHEMA = binary_sensor.binary_sensor_schema(
    device_class=DEVICE_CLASS_CONNECTIVITY,
    entity_category=ENTITY_CATEGORY_DIAGNOSTIC,
).extend(TELINK_CHILD_SCHEMA)

async def to_code(config: dict[str, Any]) -> None:
    parent = await cg.get_variable(config[CONF_TELINK_ID])
    var = await binary_sensor.new_binary_sensor(config)
    cg.add(parent.set_connected_sensor(var))
