from typing import Any

import esphome.codegen as cg
import esphome.config_validation as cv
from esphome.components import binary_sensor
from esphome.const import (
    DEVICE_CLASS_BATTERY,
    DEVICE_CLASS_BATTERY_CHARGING,
    DEVICE_CLASS_CONNECTIVITY,
    DEVICE_CLASS_POWER,
    DEVICE_CLASS_PROBLEM,
    ENTITY_CATEGORY_DIAGNOSTIC,
)

from . import APC_UPS_CHILD_SCHEMA, CONF_APC_UPS_ID, apc_ups_ns

DEPENDENCIES = ["apc_ups"]

# config key -> (BinaryKind, schema)
BINARY_SENSORS = {
    # Talking to the UPS over USB
    "connected": (
        "BINARY_CONNECTED",
        binary_sensor.binary_sensor_schema(
            device_class=DEVICE_CLASS_CONNECTIVITY, entity_category=ENTITY_CATEGORY_DIAGNOSTIC
        ),
    ),
    # On line power (off = on battery)
    "online": ("BINARY_ONLINE", binary_sensor.binary_sensor_schema(device_class=DEVICE_CLASS_POWER)),
    "charging": ("BINARY_CHARGING", binary_sensor.binary_sensor_schema(device_class=DEVICE_CLASS_BATTERY_CHARGING)),
    # The battery device class means "low" when on
    "low_battery": ("BINARY_LOW_BATTERY", binary_sensor.binary_sensor_schema(device_class=DEVICE_CLASS_BATTERY)),
    "replace_battery": ("BINARY_REPLACE_BATTERY", binary_sensor.binary_sensor_schema(device_class=DEVICE_CLASS_PROBLEM)),
    "overload": ("BINARY_OVERLOAD", binary_sensor.binary_sensor_schema(device_class=DEVICE_CLASS_PROBLEM)),
}

CONFIG_SCHEMA = APC_UPS_CHILD_SCHEMA.extend(
    {cv.Optional(key): schema for key, (_, schema) in BINARY_SENSORS.items()}
)


async def to_code(config: dict[str, Any]) -> None:
    hub = await cg.get_variable(config[CONF_APC_UPS_ID])
    for key, (kind, _) in BINARY_SENSORS.items():
        if conf := config.get(key):
            sens = await binary_sensor.new_binary_sensor(conf)
            cg.add(hub.set_binary_sensor(getattr(apc_ups_ns, kind), sens))
