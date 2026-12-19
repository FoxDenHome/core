from typing import Any

import esphome.codegen as cg
import esphome.config_validation as cv
from esphome.components import fan
from esphome.const import CONF_SPEED_COUNT

from .. import CONF_TELINK_ID, TELINK_CHILD_SCHEMA, telink_ns

DEPENDENCIES = ["telink"]

TelinkFan = telink_ns.class_("TelinkFan", cg.Component, fan.Fan)

CONFIG_SCHEMA = (
    fan.fan_schema(
        TelinkFan,
        default_restore_mode="RESTORE_DEFAULT_ON",
    )
    .extend({
        cv.Optional(CONF_SPEED_COUNT, default=100): cv.int_range(min=1, max=255),
    })
    .extend(TELINK_CHILD_SCHEMA)
    .extend(cv.COMPONENT_SCHEMA)
)

async def to_code(config: dict[str, Any]) -> None:
    parent = await cg.get_variable(config[CONF_TELINK_ID])
    var = await fan.new_fan(config, config[CONF_SPEED_COUNT])
    await cg.register_component(var, config)
    cg.add(var.set_parent(parent))
