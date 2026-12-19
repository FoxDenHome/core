from typing import Any

import esphome.codegen as cg
import esphome.config_validation as cv
from esphome.components import button

from .. import CONF_UPLIFT_ID, UPLIFT_CHILD_SCHEMA, uplift_ns

DEPENDENCIES = ["uplift"]

CONF_PRESET = "preset"

UpliftPresetButton = uplift_ns.class_("UpliftPresetButton", button.Button, cg.Component)

CONFIG_SCHEMA = (
    button.button_schema(UpliftPresetButton)
    .extend({
        cv.Required(CONF_PRESET): cv.int_range(min=1, max=4),
    })
    .extend(UPLIFT_CHILD_SCHEMA)
    .extend(cv.COMPONENT_SCHEMA)
)

async def to_code(config: dict[str, Any]) -> None:
    parent = await cg.get_variable(config[CONF_UPLIFT_ID])
    var = await button.new_button(config)
    await cg.register_component(var, config)
    cg.add(var.set_parent(parent))
    cg.add(var.set_preset(config[CONF_PRESET]))
