from typing import Any, TypedDict

import esphome.codegen as cg
import esphome.config_validation as cv
from esphome.components import sensor
from esphome.const import (
    DEVICE_CLASS_BATTERY,
    DEVICE_CLASS_CURRENT,
    DEVICE_CLASS_DURATION,
    DEVICE_CLASS_FREQUENCY,
    DEVICE_CLASS_POWER,
    DEVICE_CLASS_TEMPERATURE,
    DEVICE_CLASS_VOLTAGE,
    ENTITY_CATEGORY_DIAGNOSTIC,
    STATE_CLASS_MEASUREMENT,
    UNIT_AMPERE,
    UNIT_CELSIUS,
    UNIT_HERTZ,
    UNIT_PERCENT,
    UNIT_SECOND,
    UNIT_VOLT,
    UNIT_WATT,
)

from . import APC_UPS_CHILD_SCHEMA, CONF_APC_UPS_ID, apc_ups_ns

DEPENDENCIES = ["apc_ups"]


class _SensorSchemaArgs(TypedDict, total=False):
    """The keyword arguments of sensor.sensor_schema() that _schema passes."""

    unit_of_measurement: str
    accuracy_decimals: int
    state_class: str
    device_class: str
    entity_category: str
    icon: str


def _schema(
    unit: str, device_class: str | None, accuracy: int, diagnostic: bool = False, icon: str | None = None
) -> cv.Schema:
    kwargs: _SensorSchemaArgs = {
        "unit_of_measurement": unit,
        "accuracy_decimals": accuracy,
        "state_class": STATE_CLASS_MEASUREMENT,
    }
    if device_class:
        kwargs["device_class"] = device_class
    if diagnostic:
        kwargs["entity_category"] = ENTITY_CATEGORY_DIAGNOSTIC
    if icon:
        kwargs["icon"] = icon
    return sensor.sensor_schema(**kwargs)


# config key -> (UpsValue, schema)
SENSORS = {
    "battery_level": ("BATTERY_CHARGE", _schema(UNIT_PERCENT, DEVICE_CLASS_BATTERY, 0)),
    "battery_runtime": ("BATTERY_RUNTIME", _schema(UNIT_SECOND, DEVICE_CLASS_DURATION, 0)),
    "battery_voltage": ("BATTERY_VOLTAGE", _schema(UNIT_VOLT, DEVICE_CLASS_VOLTAGE, 1)),
    "battery_voltage_nominal": ("BATTERY_VOLTAGE_NOMINAL", _schema(UNIT_VOLT, DEVICE_CLASS_VOLTAGE, 0, True)),
    "battery_temperature": ("BATTERY_TEMPERATURE", _schema(UNIT_CELSIUS, DEVICE_CLASS_TEMPERATURE, 1)),
    "input_voltage": ("INPUT_VOLTAGE", _schema(UNIT_VOLT, DEVICE_CLASS_VOLTAGE, 1)),
    "input_frequency": ("INPUT_FREQUENCY", _schema(UNIT_HERTZ, DEVICE_CLASS_FREQUENCY, 1)),
    "input_transfer_low": ("INPUT_TRANSFER_LOW", _schema(UNIT_VOLT, DEVICE_CLASS_VOLTAGE, 0, True)),
    "input_transfer_high": ("INPUT_TRANSFER_HIGH", _schema(UNIT_VOLT, DEVICE_CLASS_VOLTAGE, 0, True)),
    "output_voltage": ("OUTPUT_VOLTAGE", _schema(UNIT_VOLT, DEVICE_CLASS_VOLTAGE, 1)),
    "output_frequency": ("OUTPUT_FREQUENCY", _schema(UNIT_HERTZ, DEVICE_CLASS_FREQUENCY, 1)),
    "output_current": ("OUTPUT_CURRENT", _schema(UNIT_AMPERE, DEVICE_CLASS_CURRENT, 2)),
    "load": ("LOAD", _schema(UNIT_PERCENT, None, 0, icon="mdi:gauge")),
    "power": ("POWER", _schema(UNIT_WATT, DEVICE_CLASS_POWER, 0)),
    "power_nominal": ("POWER_NOMINAL", _schema(UNIT_WATT, DEVICE_CLASS_POWER, 0, True)),
}

CONFIG_SCHEMA = APC_UPS_CHILD_SCHEMA.extend(
    {cv.Optional(key): schema for key, (_, schema) in SENSORS.items()}
)


async def to_code(config: dict[str, Any]) -> None:
    hub = await cg.get_variable(config[CONF_APC_UPS_ID])
    for key, (value, _) in SENSORS.items():
        if conf := config.get(key):
            sens = await sensor.new_sensor(conf)
            cg.add(hub.set_sensor(getattr(apc_ups_ns, value), sens))
