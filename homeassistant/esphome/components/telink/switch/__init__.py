from typing import Any

import esphome.codegen as cg
import esphome.config_validation as cv
from esphome.components import switch

from .. import CONF_TELINK_ID, TELINK_CHILD_SCHEMA, telink_ns

DEPENDENCIES = ["telink"]

TelinkBreatheSwitch = telink_ns.class_("TelinkBreatheSwitch", switch.Switch, cg.Component)

CONFIG_SCHEMA = (
    switch.switch_schema(
        TelinkBreatheSwitch,
        default_restore_mode="RESTORE_DEFAULT_OFF",
    )
    .extend(TELINK_CHILD_SCHEMA)
    .extend(cv.COMPONENT_SCHEMA)
)

async def to_code(config: dict[str, Any]) -> None:
    parent = await cg.get_variable(config[CONF_TELINK_ID])
    var = await switch.new_switch(config)
    await cg.register_component(var, config)
    cg.add(var.set_parent(parent))
