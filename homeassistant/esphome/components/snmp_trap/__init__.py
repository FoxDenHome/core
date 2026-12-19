"""snmp_trap: receive SNMPv1/v2c traps over UDP and fire an automation for each one."""

from typing import Any

import esphome.codegen as cg
import esphome.config_validation as cv
from esphome import automation
from esphome.const import CONF_ID, CONF_PORT

CODEOWNERS: list[str] = []
DEPENDENCIES = ["esp32", "network"]

snmp_trap_ns = cg.esphome_ns.namespace("snmp_trap")
SnmpTrapReceiver = snmp_trap_ns.class_("SnmpTrapReceiver", cg.Component)

CONF_COMMUNITY = "community"
CONF_SOURCES = "sources"
CONF_ON_TRAP = "on_trap"

CONFIG_SCHEMA = cv.Schema(
    {
        cv.GenerateID(): cv.declare_id(SnmpTrapReceiver),
        cv.Optional(CONF_PORT, default=162): cv.port,
        # Only accept traps carrying this community (v1/v2c). Empty accepts any.
        cv.Optional(CONF_COMMUNITY, default=""): cv.string,
        # Hostnames or IPv4 addresses allowed to send traps, re-resolved every few minutes. Empty accepts any.
        cv.Optional(CONF_SOURCES, default=[]): cv.ensure_list(cv.string_strict),
        cv.Optional(CONF_ON_TRAP): automation.validate_automation({}),
    }
).extend(cv.COMPONENT_SCHEMA)


async def to_code(config: dict[str, Any]) -> None:
    var = cg.new_Pvariable(config[CONF_ID])
    await cg.register_component(var, config)

    cg.add(var.set_port(config[CONF_PORT]))
    cg.add(var.set_community(config[CONF_COMMUNITY]))
    for host in config[CONF_SOURCES]:
        cg.add(var.add_source(host))

    await automation.build_callback_automations(
        var,
        config,
        (
            automation.CallbackAutomation(
                CONF_ON_TRAP,
                "add_on_trap_callback",
                [
                    (cg.std_string, "source"),
                    (cg.std_string, "address"),
                    (cg.std_string, "trap_oid"),
                    (cg.std_string, "values"),
                ],
            ),
        ),
    )
