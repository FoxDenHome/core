"""linescope: continuous mains waveform capture from a PCM1808 I2S ADC, with an on-device scope page."""

import gzip
from pathlib import Path
from typing import Any, TypedDict

import esphome.codegen as cg
import esphome.config_validation as cv
from esphome import automation, pins
from esphome.components import sensor, web_server_base
from esphome.components.esp32 import include_builtin_idf_component
from esphome.components.web_server_base import CONF_WEB_SERVER_BASE_ID
from esphome.const import CONF_ID, CONF_SAMPLE_RATE
from esphome.core import EsphomeError

CODEOWNERS: list[str] = []
DEPENDENCIES = ["esp32", "network"]
AUTO_LOAD = ["web_server_base", "sensor"]

linescope_ns = cg.esphome_ns.namespace("linescope")
LineScope = linescope_ns.class_("LineScope", cg.Component)

CONF_MCLK_PIN = "mclk_pin"
CONF_BCLK_PIN = "bclk_pin"
CONF_LRCLK_PIN = "lrclk_pin"
CONF_DIN_PIN = "din_pin"
CONF_GAIN_A = "gain_a"
CONF_GAIN_B = "gain_b"
CONF_INVERT_B = "invert_b"
CONF_SWAP_CHANNELS = "swap_channels"
CONF_HYSTERESIS = "hysteresis"
CONF_CLOCK_PPM = "clock_ppm"
CONF_RING_SIZE = "ring_size"
CONF_TREND_SIZE = "trend_size"
CONF_HARMONICS = "harmonics"
CONF_ANALYSIS_CYCLES = "analysis_cycles"
CONF_REPORT_INTERVAL = "report_interval"
CONF_CAPTURE_BUFFER = "capture_buffer"
CONF_ON_CAPTURE = "on_capture"

UNIT_V = "V"
UNIT_HZ = "Hz"
UNIT_PCT = "%"
UNIT_DEG = "°"


def _volt(icon: str = "mdi:sine-wave") -> cv.Schema:
    return sensor.sensor_schema(
        unit_of_measurement=UNIT_V,
        icon=icon,
        accuracy_decimals=2,
        device_class="voltage",
        state_class="measurement",
    )


class _SensorSchemaArgs(TypedDict, total=False):
    """The keyword arguments of sensor.sensor_schema() that _ratio passes."""

    icon: str
    accuracy_decimals: int
    state_class: str
    unit_of_measurement: str


def _ratio(unit: str | None, icon: str, decimals: int = 3) -> cv.Schema:
    kwargs: _SensorSchemaArgs = {"icon": icon, "accuracy_decimals": decimals, "state_class": "measurement"}
    if unit is not None:
        kwargs["unit_of_measurement"] = unit
    return sensor.sensor_schema(**kwargs)


# key -> (setter, schema)
SENSORS = {
    "voltage_a": ("set_voltage_a_sensor", _volt()),
    "voltage_b": ("set_voltage_b_sensor", _volt()),
    "voltage_ab": ("set_voltage_ab_sensor", _volt()),
    "peak_to_peak_a": ("set_vpp_a_sensor", _volt("mdi:arrow-expand-vertical")),
    "peak_to_peak_b": ("set_vpp_b_sensor", _volt("mdi:arrow-expand-vertical")),
    "crest_factor_a": ("set_crest_a_sensor", _ratio(None, "mdi:chart-bell-curve")),
    "crest_factor_b": ("set_crest_b_sensor", _ratio(None, "mdi:chart-bell-curve")),
    "cycle_min_a": ("set_cycle_min_a_sensor", _volt("mdi:arrow-collapse-down")),
    "cycle_min_b": ("set_cycle_min_b_sensor", _volt("mdi:arrow-collapse-down")),
    "cycle_max_a": ("set_cycle_max_a_sensor", _volt("mdi:arrow-collapse-up")),
    "cycle_max_b": ("set_cycle_max_b_sensor", _volt("mdi:arrow-collapse-up")),
    "thd_a": ("set_thd_a_sensor", _ratio(UNIT_PCT, "mdi:waveform", 2)),
    "thd_b": ("set_thd_b_sensor", _ratio(UNIT_PCT, "mdi:waveform", 2)),
    "frequency": (
        "set_frequency_sensor",
        sensor.sensor_schema(
            unit_of_measurement=UNIT_HZ,
            icon="mdi:sine-wave",
            accuracy_decimals=4,
            device_class="frequency",
            state_class="measurement",
        ),
    ),
    "phase_angle": ("set_phase_sensor", _ratio(UNIT_DEG, "mdi:angle-acute", 2)),
}


def _power_of_two(value: Any) -> int:
    number: int = cv.int_range(min=4096, max=262144)(value)
    if number & (number - 1):
        raise EsphomeError("ring_size must be a power of two")
    return number


CONFIG_SCHEMA = cv.Schema(
    {
        cv.GenerateID(): cv.declare_id(LineScope),
        cv.GenerateID(CONF_WEB_SERVER_BASE_ID): cv.use_id(web_server_base.WebServerBase),
        cv.Required(CONF_MCLK_PIN): pins.internal_gpio_output_pin_number,
        cv.Required(CONF_BCLK_PIN): pins.internal_gpio_output_pin_number,
        cv.Required(CONF_LRCLK_PIN): pins.internal_gpio_output_pin_number,
        cv.Required(CONF_DIN_PIN): pins.internal_gpio_input_pin_number,
        cv.Optional(CONF_SAMPLE_RATE, default=48000): cv.int_range(min=16000, max=96000),
        # Mains volts at ADC full scale. Default fits 9-12 VAC wall wart + 47k/2k divider; calibrate!
        cv.Optional(CONF_GAIN_A, default=367.0): cv.positive_float,
        cv.Optional(CONF_GAIN_B, default=367.0): cv.positive_float,
        cv.Optional(CONF_INVERT_B, default=False): cv.boolean,
        cv.Optional(CONF_SWAP_CHANNELS, default=False): cv.boolean,
        cv.Optional(CONF_HYSTERESIS, default=10.0): cv.positive_float,
        cv.Optional(CONF_CLOCK_PPM, default=0.0): cv.float_range(min=-1000, max=1000),
        cv.Optional(CONF_REPORT_INTERVAL, default="1s"): cv.All(
            cv.positive_time_period_milliseconds,
            cv.Range(min=cv.TimePeriod(milliseconds=200), max=cv.TimePeriod(seconds=60)),
        ),
        cv.Optional(CONF_RING_SIZE, default=16384): _power_of_two,
        cv.Optional(CONF_TREND_SIZE, default=1200): cv.int_range(min=60, max=36000),
        cv.Optional(CONF_HARMONICS, default=25): cv.int_range(min=1, max=25),
        cv.Optional(CONF_ANALYSIS_CYCLES, default=10): cv.int_range(min=1, max=60),
        # Longest capture (before + after). Needs PSRAM: ~2 x 288 KB per second at 48 kHz. 0s disables.
        cv.Optional(CONF_CAPTURE_BUFFER, default="10s"): cv.All(
            cv.positive_time_period_milliseconds,
            cv.Range(max=cv.TimePeriod(seconds=60)),
        ),
        cv.Optional(CONF_ON_CAPTURE): automation.validate_automation({}),
        **{cv.Optional(key): schema for key, (_, schema) in SENSORS.items()},
    }
).extend(cv.COMPONENT_SCHEMA)


_SCRIPT_TAG = b'<script src="scope.js"></script>'


def _page_bytes() -> bytes:
    """scope.html with its script inlined: scope.js, which nix builds from scope.ts (homeassistant.nix)."""
    here = Path(__file__).parent
    script = here / "scope.js"
    if not script.is_file():
        raise EsphomeError(
            f"linescope: {script} is missing: it is built from scope.ts "
            "(esbuild scope.ts --format=iife --target=es2020 --minify --outfile=scope.js)"
        )
    html = (here / "scope.html").read_bytes()
    if html.count(_SCRIPT_TAG) != 1:
        raise EsphomeError(f"linescope: scope.html needs exactly one {_SCRIPT_TAG.decode()}")
    html = html.replace(_SCRIPT_TAG, b"<script>" + script.read_bytes() + b"</script>")
    return gzip.compress(html, compresslevel=9, mtime=0)


async def to_code(config: dict[str, Any]) -> None:
    include_builtin_idf_component("esp_driver_i2s")

    base = await cg.get_variable(config[CONF_WEB_SERVER_BASE_ID])
    var = cg.new_Pvariable(config[CONF_ID], base)
    await cg.register_component(var, config)

    cg.add(
        var.set_pins(
            config[CONF_MCLK_PIN],
            config[CONF_BCLK_PIN],
            config[CONF_LRCLK_PIN],
            config[CONF_DIN_PIN],
        )
    )
    cg.add(var.set_sample_rate(config[CONF_SAMPLE_RATE]))
    cg.add(var.set_gain_a(config[CONF_GAIN_A]))
    cg.add(var.set_gain_b(config[CONF_GAIN_B]))
    cg.add(var.set_invert_b(config[CONF_INVERT_B]))
    cg.add(var.set_swap_channels(config[CONF_SWAP_CHANNELS]))
    cg.add(var.set_hysteresis(config[CONF_HYSTERESIS]))
    cg.add(var.set_clock_ppm(config[CONF_CLOCK_PPM]))
    cg.add(var.set_update_interval_s(config[CONF_REPORT_INTERVAL].total_milliseconds / 1000.0))
    cg.add(var.set_ring_size(config[CONF_RING_SIZE]))
    cg.add(var.set_trend_size(config[CONF_TREND_SIZE]))
    cg.add(var.set_harmonics(config[CONF_HARMONICS]))
    cg.add(var.set_analysis_cycles(config[CONF_ANALYSIS_CYCLES]))
    cg.add(var.set_capture_seconds(config[CONF_CAPTURE_BUFFER].total_milliseconds / 1000.0))

    page = _page_bytes()
    body = ",".join(str(b) for b in page)
    cg.add_global(cg.RawStatement(f"static const uint8_t LINESCOPE_PAGE_GZ[{len(page)}] = {{{body}}};"))
    cg.add(var.set_page(cg.RawExpression("LINESCOPE_PAGE_GZ"), len(page)))

    for key, (setter, _) in SENSORS.items():
        if key in config:
            sens = await sensor.new_sensor(config[key])
            cg.add(getattr(var, setter)(sens))

    await automation.build_callback_automations(
        var,
        config,
        (
            automation.CallbackAutomation(
                CONF_ON_CAPTURE,
                "add_on_capture_callback",
                [
                    (cg.uint32, "capture_id"),
                    (cg.float_, "duration"),
                    (cg.float_, "trigger_offset"),
                    (cg.std_string, "url"),
                    (cg.std_string, "reason"),
                ],
            ),
        ),
    )
