"""update platform that flashes an AVR through its stk500v2 bootloader.

The image (Intel HEX or raw binary) is built into the firmware. The AVR's own
firmware reports what it runs: version_command makes it answer a line that
starts with version_reply, followed by "<length> <crc32>", the length in
decimal and the CRC-32 (as zlib computes it) in 8 lowercase hex digits of the
image's bytes as they are in its flash. If that differs from the image here,
an update is available (and installed by itself with auto_update). An AVR
that doesn't answer is "unknown" (no state in HA) and asked again every 30 s:
only a firmware it reports as different gets flashed. After each unanswered
query it gets the bootloader's "leave" message, which starts the application
of an AVR that sits in its bootloader (one powered on together with this ESP
hears its boot ROM's output, and our own queries would keep it there).

restart_avr() restarts the AVR's application: into the bootloader and out
again at once.

on_ready runs when the AVR's firmware has reported its version for the first
time after this ESP's boot, a flash, a time without answers, or a restart of
the AVR, which its firmware announces with ready_line. Use it to send the AVR
the state it doesn't keep across a restart.

To flash, the AVR has to be brought into its bootloader: with reset_pin
(driven low to reset it), or with bootloader_command, which the AVR's firmware
answers by jumping into its bootloader. Without reset_pin, a firmware that
doesn't know bootloader_command (or a flash that broke off and left none) has
to be flashed some other way, over USB say.
"""

import zlib
from pathlib import Path
from typing import Any

import esphome.codegen as cg
import esphome.config_validation as cv
from esphome import automation, pins
from esphome.components import uart, update
from esphome.const import CONF_RAW_DATA_ID, CONF_RESET_PIN, CONF_TRIGGER_ID

DEPENDENCIES = ["uart"]

CONF_FIRMWARE = "firmware"
CONF_BOOTLOADER_COMMAND = "bootloader_command"
CONF_VERSION_COMMAND = "version_command"
CONF_VERSION_REPLY = "version_reply"
CONF_SIGNATURE = "signature"
CONF_PAGE_SIZE = "page_size"
CONF_AUTO_UPDATE = "auto_update"
CONF_READY_LINE = "ready_line"
CONF_ON_READY = "on_ready"

stk500v2_ns = cg.esphome_ns.namespace("stk500v2")
Stk500v2Update = stk500v2_ns.class_(
    "Stk500v2Update", update.UpdateEntity, cg.Component, uart.UARTDevice
)
ReadyTrigger = stk500v2_ns.class_("ReadyTrigger", automation.Trigger.template())


def read_intel_hex(text: str) -> bytes:
    """The flash image an Intel HEX file describes, gaps filled with 0xFF."""
    memory: dict[int, int] = {}
    base = 0
    for number, line in enumerate(text.splitlines(), 1):
        line = line.strip()
        if not line:
            continue
        if not line.startswith(":"):
            raise ValueError(f"line {number}: not an Intel HEX record")
        record = bytes.fromhex(line[1:])
        if len(record) < 5 or len(record) != record[0] + 5 or sum(record) & 0xFF:
            raise ValueError(f"line {number}: bad length or checksum")
        length, address, kind, data = record[0], int.from_bytes(record[1:3]), record[3], record[4:-1]
        if kind == 0x00:
            for i, byte in enumerate(data[:length]):
                memory[base + address + i] = byte
        elif kind == 0x01:
            break
        elif kind == 0x02:
            base = int.from_bytes(data) << 4
        elif kind == 0x04:
            base = int.from_bytes(data) << 16
        # 0x03 and 0x05 (start addresses) mean nothing to a bootloader
    if not memory:
        raise ValueError("no data")
    image = bytearray(b"\xff" * (max(memory) + 1))
    for address, byte in memory.items():
        image[address] = byte
    return bytes(image)


def read_image(path: Path) -> bytes:
    if path.suffix.lower() in (".hex", ".ihex"):
        return read_intel_hex(path.read_text(encoding="ascii"))
    return path.read_bytes()


def validate_firmware(value: Any) -> Path:
    path = cv.file_(value)
    try:
        image = read_image(path)
    except (OSError, ValueError) as err:
        raise cv.Invalid(f"Can't read the firmware image {path}: {err}") from err
    if not image:
        raise cv.Invalid(f"The firmware image {path} is empty")
    return path


CONFIG_SCHEMA = cv.All(
    update.update_schema(
        Stk500v2Update, device_class="firmware", entity_category="config"
    )
    .extend(
        {
            cv.GenerateID(CONF_RAW_DATA_ID): cv.declare_id(cg.uint8),
            cv.Required(CONF_FIRMWARE): validate_firmware,
            cv.Required(CONF_VERSION_COMMAND): cv.string_strict,
            cv.Required(CONF_VERSION_REPLY): cv.string_strict,
            cv.Optional(CONF_BOOTLOADER_COMMAND): cv.string_strict,
            cv.Optional(CONF_RESET_PIN): pins.gpio_output_pin_schema,
            # The ATmega2560's
            cv.Optional(CONF_SIGNATURE, default=0x1E9801): cv.hex_uint32_t,
            cv.Optional(CONF_PAGE_SIZE, default=256): cv.one_of(64, 128, 256, int=True),
            cv.Optional(CONF_AUTO_UPDATE, default=True): cv.boolean,
            cv.Optional(CONF_READY_LINE): cv.string_strict,
            cv.Optional(CONF_ON_READY): automation.validate_automation(
                {cv.GenerateID(CONF_TRIGGER_ID): cv.declare_id(ReadyTrigger)}
            ),
        }
    )
    .extend(uart.UART_DEVICE_SCHEMA)
    .extend(cv.COMPONENT_SCHEMA),
    cv.has_at_least_one_key(CONF_RESET_PIN, CONF_BOOTLOADER_COMMAND),
)

FINAL_VALIDATE_SCHEMA = uart.final_validate_device_schema(
    "stk500v2", require_tx=True, require_rx=True
)


async def to_code(config: dict[str, Any]) -> None:
    var = await update.new_update(config)
    await cg.register_component(var, config)
    await uart.register_uart_device(var, config)

    image = read_image(config[CONF_FIRMWARE])
    data = cg.progmem_array(config[CONF_RAW_DATA_ID], list(image))
    cg.add(var.set_image(data, len(image), zlib.crc32(image)))
    cg.add(var.set_version_command(config[CONF_VERSION_COMMAND]))
    cg.add(var.set_version_reply(config[CONF_VERSION_REPLY]))
    if CONF_BOOTLOADER_COMMAND in config:
        cg.add(var.set_bootloader_command(config[CONF_BOOTLOADER_COMMAND]))
    if CONF_RESET_PIN in config:
        pin = await cg.gpio_pin_expression(config[CONF_RESET_PIN])
        cg.add(var.set_reset_pin(pin))
    cg.add(var.set_signature(config[CONF_SIGNATURE]))
    cg.add(var.set_page_size(config[CONF_PAGE_SIZE]))
    cg.add(var.set_auto_update(config[CONF_AUTO_UPDATE]))
    if CONF_READY_LINE in config:
        cg.add(var.set_ready_line(config[CONF_READY_LINE]))
    for conf in config.get(CONF_ON_READY, []):
        trigger = cg.new_Pvariable(conf[CONF_TRIGGER_ID], var)
        await automation.build_automation(trigger, [], conf)
