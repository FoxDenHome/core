from typing import Any

import esphome.codegen as cg
import esphome.config_validation as cv
from esphome.components import ble_client
from esphome.const import CONF_ID, CONF_PASSWORD

DEPENDENCIES = ["ble_client"]
MULTI_CONF = True

CONF_TELINK_ID = "telink_id"
CONF_MESH_NAME = "mesh_name"

telink_ns = cg.esphome_ns.namespace("telink")
Telink = telink_ns.class_("Telink", cg.Component, ble_client.BLEClientNode)

CONFIG_SCHEMA = (
    cv.Schema({
        cv.GenerateID(): cv.declare_id(Telink),
        cv.Optional(CONF_MESH_NAME, default="telink_mesh0"): cv.string_strict,
        cv.Optional(CONF_PASSWORD, default="123"): cv.sensitive(cv.string_strict),
    })
    .extend(ble_client.BLE_CLIENT_SCHEMA)
    .extend(cv.COMPONENT_SCHEMA)
)

TELINK_CHILD_SCHEMA = cv.Schema({
    cv.GenerateID(CONF_TELINK_ID): cv.use_id(Telink),
})

async def to_code(config: dict[str, Any]) -> None:
    var = cg.new_Pvariable(config[CONF_ID])
    await cg.register_component(var, config)
    await ble_client.register_ble_node(var, config)
    cg.add(var.set_mesh_name(config[CONF_MESH_NAME]))
    cg.add(var.set_mesh_password(config[CONF_PASSWORD]))
