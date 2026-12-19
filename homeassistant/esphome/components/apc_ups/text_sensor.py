from typing import Any

import esphome.codegen as cg
import esphome.config_validation as cv
from esphome.components import text_sensor
from esphome.const import ENTITY_CATEGORY_DIAGNOSTIC

from . import APC_UPS_CHILD_SCHEMA, CONF_APC_UPS_ID, apc_ups_ns

DEPENDENCIES = ["apc_ups"]


def _diagnostic(icon: str) -> cv.Schema:
    return text_sensor.text_sensor_schema(entity_category=ENTITY_CATEGORY_DIAGNOSTIC, icon=icon)


# config key -> (TextKind, schema)
TEXT_SENSORS = {
    # "Online, Charging", "On battery, Low battery", "Disconnected", ...
    "status": ("TEXT_STATUS", text_sensor.text_sensor_schema(icon="mdi:power-plug-battery")),
    "model": ("TEXT_MODEL", _diagnostic("mdi:information-outline")),
    "firmware": ("TEXT_FIRMWARE", _diagnostic("mdi:chip")),
    "serial_number": ("TEXT_SERIAL", _diagnostic("mdi:barcode")),
    "manufacturer": ("TEXT_MANUFACTURER", _diagnostic("mdi:factory")),
    "self_test_result": ("TEXT_SELF_TEST_RESULT", _diagnostic("mdi:battery-check")),
    "battery_date": ("TEXT_BATTERY_DATE", _diagnostic("mdi:calendar")),
}

CONFIG_SCHEMA = APC_UPS_CHILD_SCHEMA.extend(
    {cv.Optional(key): schema for key, (_, schema) in TEXT_SENSORS.items()}
)


async def to_code(config: dict[str, Any]) -> None:
    hub = await cg.get_variable(config[CONF_APC_UPS_ID])
    for key, (kind, _) in TEXT_SENSORS.items():
        if conf := config.get(key):
            sens = await text_sensor.new_text_sensor(conf)
            cg.add(hub.set_text_sensor(getattr(apc_ups_ns, kind), sens))
