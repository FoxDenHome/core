from typing import Any

import esphome.codegen as cg
import esphome.config_validation as cv
from esphome.components import output, uart
from esphome.const import CONF_ID

DEPENDENCIES = ["uart"]
MULTI_CONF = True

CONF_UPLIFT_ID = "uplift_id"
CONF_BIT1_OUTPUT = "bit1_output"
CONF_BIT2_OUTPUT = "bit2_output"
CONF_BIT4_OUTPUT = "bit4_output"

uplift_ns = cg.esphome_ns.namespace("uplift")
Uplift = uplift_ns.class_("Uplift", cg.Component, uart.UARTDevice)

CONFIG_SCHEMA = (
    cv.Schema({
        cv.GenerateID(): cv.declare_id(Uplift),
        cv.Optional(CONF_BIT1_OUTPUT): cv.use_id(output.BinaryOutput),
        cv.Optional(CONF_BIT2_OUTPUT): cv.use_id(output.BinaryOutput),
        cv.Optional(CONF_BIT4_OUTPUT): cv.use_id(output.BinaryOutput),
    })
    .extend(uart.UART_DEVICE_SCHEMA)
    .extend(cv.COMPONENT_SCHEMA)
)

UPLIFT_CHILD_SCHEMA = cv.Schema({
    cv.GenerateID(CONF_UPLIFT_ID): cv.use_id(Uplift),
})

async def to_code(config: dict[str, Any]) -> None:
    var = cg.new_Pvariable(config[CONF_ID])
    await cg.register_component(var, config)
    await uart.register_uart_device(var, config)
    for key, setter in (
        (CONF_BIT1_OUTPUT, var.set_bit1_output),
        (CONF_BIT2_OUTPUT, var.set_bit2_output),
        (CONF_BIT4_OUTPUT, var.set_bit4_output),
    ):
        if key in config:
            out = await cg.get_variable(config[key])
            cg.add(setter(out))
