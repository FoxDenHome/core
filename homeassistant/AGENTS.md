# AGENTS.md

This directory is the YAML of the Home Assistant instance at
https://homeassistant.foxden.network/ (its config directory, `/var/lib/hass`),
plus the ESPHome device configs that live under it (`esphome/`). It used to be
the HomeAssistant/config repo (archived; its history is there).

This directory is the source of truth. On every start, Home Assistant's unit
copies it (minus `esphome/`) into `/var/lib/hass`, and ESPHome's unit copies
`esphome/` into `/var/lib/hass/esphome` (`hassConfigSync` / `esphomeConfigSync`
in `nix/modules/nixos/services/homeassistant.nix`). The copies are plain
writable files, so the HA UI, the ESPHome dashboard and the code-server can be
used to try a change on the live box, but the next deploy or restart puts back
what's here. Anything worth keeping goes into a PR against this directory. A
file deleted here is deleted on the box at the next start, too (the units keep
a manifest of what they copied); files that were never here (`.storage/`,
`secrets.yaml`, ...) are left alone. Nothing here is built or tested in CI,
except ruff over the Python and the nixie clock (`nixieclock.yml`).

## Layout

| Path | What it is |
| --- | --- |
| `configuration.yaml` | Main HA config: recorder, template sensors/switches, `shell_command`, ZHA, OIDC auth |
| `automations.yaml` | All automations, maintained by hand in this repo |
| `scripts.yaml` | All scripts, maintained by hand in this repo |
| `scenes.yaml`, `groups.yaml` | Empty, kept because `configuration.yaml` includes them |
| `blueprints/` | Stock HA blueprints only |
| `scripts/` | Shell helpers run on the HA host (e.g. flashing a CC1101Duino with avrdude) |
| `prometheus_node_exporter/` | Node exporter web config |
| `www/` | Static files served at `/local/` (floorplan image) |
| `esphome/` | ESPHome device configs, shared packages, and local external components |

Never here (only on the box): `secrets.yaml`, `.storage/`,
`custom_components/`, `themes/`, `shutdownd/` (mTLS client cert/key),
`esphome/secrets.yaml`. So you can't see UI-configured integrations, the entity
registry, or HACS components. Don't invent entity IDs: copy them from existing
config, or look them up on the live instance (see below).

## Home Assistant config

- Use modern syntax: `triggers:` / `trigger:`, `conditions:`, `actions:` /
  `action:`, not the old `platform:` / `service:` forms.
- Automations get a stable, snake_case `id` that matches what they do
  (`attic_fan_temperature`), an `alias`, and a `description`. Scripts are keyed
  the same way.
- Every automation and script lives in this repo, not in the HA UI. If
  something would normally be clicked together in the UI, write it as YAML
  here instead. (The UI editor also strips YAML comments on save.)
- Comments explain *why* (hysteresis bands, quirks, why something can't use
  the obvious integration).
- Guard templates with `has_value(...)` / defaults (`| float`, `| int(0)`) so
  unavailable entities don't throw.
- Template entities need a `unique_id`.
- Logic that only concerns one device can go into its ESPHome firmware
  instead (e.g. the nixie clock's air quality alerts).
- Node-RED used to handle a lot of this and has been removed; older commits
  saying "Move X from Node-RED to HA" are history, not ongoing work.
- Secrets use `!secret name`. You can't edit the ignored `secrets.yaml`, so
  tell the user which keys they need to add.

## ESPHome

### Device files

Top-level `esphome/*.yaml` files are devices, named
`<type>-<device-name>.yaml` (`airgradient-den.yaml`, `uplift-dori-desk.yaml`,
`custom-clock-nixie-dori.yaml`). A device sets two substitutions and pulls in
a base package:

```yaml
substitutions:
  friendly_name: "Den Desk"
  device_name: "den-desk"

packages:
  custom: !include base/uplift.yaml
```

Then it adds or overrides whatever is device-specific. Hardware families
(AirGradient, Uplift desks, LED strips) stay tiny; `custom-*` devices carry
their own config on top of `base/custom.yaml`.

### Base packages (`esphome/base/`)

Packages chain like this:

```
common-no-wifi.yaml   esphome name, logger, api (encrypted), ota, restart buttons, status
└─ common.yaml        + wifi, wifi signal sensor, local external_components
   ├─ custom.yaml     type_prefix "Custom" / "custom"
   ├─ airgradient.yaml, uplift.yaml, led-strip-*.yaml, athom-presence-sensor.yaml, ...
   └─ (rp2040 / no-wifi variants: common-rp2040.yaml, custom-rp2040.yaml, custom-no-wifi.yaml)
esp32-common.yaml     esp-idf framework defaults for every ESP32 variant (S3, ...)
└─ esp32.yaml         + sram1_as_iram; add alongside the others for original ESP32 boards
esp32-p4.yaml         Waveshare ESP32-P4 boards (variant, clocks, flash, PSRAM, UART0 console);
                      devices still set engineering_sample for their chip revision
upsmon.yaml           UPS monitor family: ESP32-P4 on Ethernet (no Wi-Fi) + apc_ups over USB
btproxy.yaml, debug.yaml, webserver.yaml   optional add-ons
```

Each family package sets `type_prefix` / `type_prefix_host`, and the node name
becomes `${type_prefix_host}-${device_name}` (e.g. `uplift-den-desk`). Don't
rename a device's `device_name` or prefix casually: it changes the hostname,
the mDNS name, and the HA device.

When something is shared by two or more devices, move it into a base package
instead of copying it.

### Local external components (`esphome/components/`)

`common.yaml` loads every directory here as a local external component. They
use the hub + child-platform pattern:

- `<name>/__init__.py` + `<name>.h/.cpp`: the hub component (`MULTI_CONF`,
  owns the UART/BLE connection).
- `<name>/<platform>.py` or `<name>/<platform>/__init__.py` + `.h/.cpp`: native
  platforms (`sensor`, `button`, `light`, `fan`, `switch`, `binary_sensor`)
  that reference the hub via a `<name>_id` `use_id` field with a generated
  default, so single-hub devices don't need to name it.

Current components:

- `uplift`: Uplift standing desk controller over UART (height sensor, preset
  buttons driven via BIT1/BIT2/BIT4 open-drain outputs). Runs on ESP8266, so
  avoid names that clash with the ESP8266 SDK macros (that's why `BITx` got
  renamed).
- `telink`: Telink BLE mesh device over `ble_client` (the Starlight projector:
  RGB/laser lights, motor fan, breathe switch, connection binary sensor).
- `apc_ups`: APC UPS on the USB host port (HID Power Device; the report
  descriptor is parsed to find each value), with `sensor`, `binary_sensor` and
  `text_sensor` platforms and an optional SNMP agent that answers like an APC
  Network Management Card (PowerNet-MIB) and sends its v1 traps.
  `hid_parser`, `ups_hid` and `snmp_mib` are plain C++ so they can be tested
  on a PC.
- `stk500v2`: an `update` platform that flashes an AVR through its stk500v2
  bootloader over the UART. The nixie clock's ESP8266 uses it to keep the
  ATmega2560 beside it on `nixieclock/` (its `.hex` is built into the
  ESP8266's firmware: `firmware/` here is filled by nix on the box, see
  `nixieclock/README.md`). The component owns the UART's receive side and
  logs the ATmega's lines. Anything else that writes to that UART
  (the clock's lambdas) must skip it while `is_flashing()`: a byte landing
  inside a page write leaves the ATmega with half an application.
  Its `on_ready` trigger fires once the ATmega answered after a restart
  (announced by `ready_line`), a flash or this ESP's boot: the clock sends the
  time and temperature again there. An ATmega that doesn't answer is
  "unknown" and is never flashed automatically; it is sent the bootloader's
  leave message, in case it sits there. `restart_avr()` (the clock's
  "Restart clock" button) restarts the ATmega through its bootloader.
- `snmp_trap`: SNMPv1/v2c trap receiver (ESP32) with an `on_trap` trigger.
  The line scope uses it to start a capture when the UPSes or the ATS report a
  power event.

Use the current ESPHome codegen API (`cg`, `cv`, `await
cg.register_component`, etc.) and match the style of the existing components.

### Firmware targets

Mix of ESP8266 (d1_mini, esp12e, esp8285), ESP32 (mostly `wemos_d1_mini32`
on esp-idf), and RP2040. Check the board before using platform-specific APIs
or components.

## Live instance

Home Assistant runs at https://homeassistant.foxden.network/ (same URL inside
and outside the network). It runs natively on islandfox (NixOS), defined in
FoxDen/core (`nix/modules/nixos/services/homeassistant.nix`), not on HAOS:
there are no add-ons. ESPHome Device Builder, Z-Wave JS UI, the Matter Server,
Vacuula and a code-server (VS Code, with a terminal) run beside it and show
up in HA's sidebar through hass_ingress. HA can't install Python packages at
runtime, so a new integration (built-in or custom) has to be added to that
nix module before it can be set up in the UI.

HA's working directory is `/var/lib/hass`, so `shell_command` and friends use paths
relative to it (`scripts/...`, `media/...`); its PATH (curl, ffmpeg, python3
with numpy and Pillow, avrdude, git, ping) is set there, too.

### API access

Use `hass-cli` (not installed globally; run it via
`uvx --from homeassistant-cli hass-cli ...`) or `curl` against the REST API.
Both read the token from the environment:

```sh
export HASS_SERVER=https://homeassistant.foxden.network
export HASS_TOKEN=...   # long-lived access token
```

If `HASS_TOKEN` isn't set, ask the user to create a long-lived access token
(Profile → Security in HA) and export it in the shell they start you from.
Don't ask them to paste it into chat, and never write it to a file in the repo
or echo it in output.

Read-only calls are fine to run on your own:

- `hass-cli state list 'sensor.attic*'`, `hass-cli entity list`,
  `hass-cli device list`: find real entity IDs and current states.
- `curl -sS -H "Authorization: Bearer $HASS_TOKEN" $HASS_SERVER/api/states/<entity_id>`

Calls that change the house (calling services, toggling things, reloading
config, restarting HA) need the user's OK first.

### Deploying

1. Merge the PR into `main`. `deploy.yml` deploys islandfox (`homeassistant/**`
   is in its paths), which restarts Home Assistant when its part changed and
   ESPHome's dashboard when `esphome/` did; the restart copies the new files in.
2. Validate on the live box: Developer tools → "Check configuration", or
   `POST /api/config/core/check_config`, and the HA log.
3. ESPHome changes: the device is recompiled and flashed over OTA from the
   ESPHome Device Builder, either by the user in its dashboard or automated. Every
   device is ESPHome, so reflashing is always an option; a device that
   fails to boot can fall back to safe mode or be reflashed over USB.

## Validating changes

Nothing runs in CI, and neither `hass` nor `esphome` is installed in the dev
checkout. Before opening a PR:

- `custom-clock-nixie-dori.yaml` needs `esphome/firmware/nixieclock.hex`
  (ignored by git): `nix build ./nix#nixieclock` and copy `nixieclock.hex`
  there. CI (`nixieclock.yml`) compiles it.
- ESPHome: `uvx esphome config esphome/<device>.yaml` (needs an
  `esphome/secrets.yaml` with the referenced keys; dummy values are fine for
  validation, but don't commit it). Run `uvx esphome compile` for C++
  component changes. Use a version close to the one islandfox runs so the
  result matches.
- HA YAML: make sure it parses, entity IDs exist on the live instance, and it
  follows the patterns above. To validate on the live box before the PR, put
  the change into `/var/lib/hass` there (code-server, or the UI) and run
  "Check configuration"; it lasts until the next restart.

Say clearly in your summary what you did and didn't validate.

## Git

Part of FoxDen/core: branch, PR and merge like the rest of the repo (see the
root `AGENTS.md`). Commit messages: short imperative summary of what changed
and where ("Move closet sensor light automation from Node-RED to HA").
