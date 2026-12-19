"""apc_ups: an APC UPS on the USB host port (HID Power Device), with an SNMP agent that
answers like an APC Network Management Card."""

from typing import Any

import esphome.codegen as cg
import esphome.config_validation as cv
from esphome.components import usb_host
from esphome.const import CONF_ID, CONF_PORT, CONF_UPDATE_INTERVAL
from esphome.core import CORE

CODEOWNERS: list[str] = []
DEPENDENCIES = ["usb_host"]
MULTI_CONF = True

CONF_APC_UPS_ID = "apc_ups_id"
CONF_SNMP = "snmp"
CONF_COMMUNITY = "community"
CONF_CONTACT = "contact"
CONF_LOCATION = "location"
CONF_TRAP_COMMUNITY = "trap_community"
CONF_TRAP_TARGETS = "trap_targets"
CONF_HOST = "host"

# American Power Conversion. Back-UPS and Smart-UPS use a few different PIDs (0002, 0003, ...);
# pid 0 takes any.
APC_VID = 0x051D

apc_ups_ns = cg.esphome_ns.namespace("apc_ups")
ApcUps = apc_ups_ns.class_("ApcUps", usb_host.USBClient)
SnmpAgent = apc_ups_ns.class_("SnmpAgent", cg.Component)


def _trap_target(value: Any) -> dict[str, Any]:
    # "host" or "host:port", or {host:, port:}
    if isinstance(value, str):
        host, _, port = value.partition(":")
        value = {CONF_HOST: host}
        if port:
            value[CONF_PORT] = port
    target: dict[str, Any] = TRAP_TARGET_SCHEMA(value)
    return target


TRAP_TARGET_SCHEMA = cv.Schema(
    {
        cv.Required(CONF_HOST): cv.string_strict,
        cv.Optional(CONF_PORT, default=162): cv.port,
    }
)

SNMP_SCHEMA = cv.Schema(
    {
        cv.GenerateID(): cv.declare_id(SnmpAgent),
        cv.Optional(CONF_PORT, default=161): cv.port,
        # Read-only community for Get/GetNext/GetBulk (v1 and v2c); Set is always refused
        cv.Optional(CONF_COMMUNITY, default="public"): cv.string,
        cv.Optional(CONF_CONTACT, default=""): cv.string,
        cv.Optional(CONF_LOCATION, default=""): cv.string,
        # SNMPv1 traps like the cards send (on battery, power restored, low battery, ...)
        cv.Optional(CONF_TRAP_TARGETS, default=[]): cv.ensure_list(_trap_target),
        cv.Optional(CONF_TRAP_COMMUNITY, default="public"): cv.string,
    }
)

CONFIG_SCHEMA = cv.COMPONENT_SCHEMA.extend(
    {
        cv.GenerateID(): cv.declare_id(ApcUps),
        cv.Optional(usb_host.CONF_VID, default=APC_VID): cv.hex_uint16_t,
        cv.Optional(usb_host.CONF_PID, default=0): cv.hex_uint16_t,
        cv.Optional(CONF_UPDATE_INTERVAL, default="5s"): cv.positive_time_period_milliseconds,
        cv.Optional(CONF_SNMP): SNMP_SCHEMA,
    }
)

APC_UPS_CHILD_SCHEMA = cv.Schema(
    {
        cv.GenerateID(CONF_APC_UPS_ID): cv.use_id(ApcUps),
    }
)


async def to_code(config: dict[str, Any]) -> None:
    var = await usb_host.register_usb_client(config)
    cg.add(var.set_update_interval(config[CONF_UPDATE_INTERVAL].total_milliseconds))
    name = CORE.friendly_name or CORE.name
    # esphome: name is required, so CORE.name is set by the time to_code runs
    assert name is not None
    cg.add(var.set_name(name))

    if snmp := config.get(CONF_SNMP):
        agent = cg.new_Pvariable(snmp[CONF_ID])
        await cg.register_component(agent, snmp)
        cg.add(agent.set_port(snmp[CONF_PORT]))
        cg.add(agent.set_community(snmp[CONF_COMMUNITY]))
        cg.add(agent.set_contact(snmp[CONF_CONTACT]))
        cg.add(agent.set_location(snmp[CONF_LOCATION]))
        cg.add(agent.set_trap_community(snmp[CONF_TRAP_COMMUNITY]))
        for target in snmp[CONF_TRAP_TARGETS]:
            cg.add(agent.add_trap_target(target[CONF_HOST], target[CONF_PORT]))
        cg.add(var.set_snmp_agent(agent))
