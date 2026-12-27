# pidfan

A fan control daemon that holds temperatures at a target with PID loops, using as little fan as that
takes, instead of mapping temperatures to speeds with a fixed curve. It runs on

- **fennec** (desktop): the fans and pump on the Corsair iCUE LINK hub, through OpenLinkHub's API.
- **capefox** (Framework Laptop 16): both fans, through the EC (`/dev/cros_ec`). The EC's firmware
  lacks the commands the kernel wants before it offers `pwm1` in hwmon.

## How it works

Fans that run at one duty are a *zone*. A zone has one or more *loops*, each a PID on one
temperature, and follows the loop that asks for the most. Once a second:

1. Each reading goes through a low-pass (`filter`, seconds). A CPU jumps by 40 K within a second and is
   back seconds after the load ends, whatever the fans do, so the loops only see what lasts.
2. The PID asks for a duty. The integral finds the duty a load really needs, whatever the room's
   temperature or the dust. It never winds up at the ends.
3. The zone takes the highest, limits how fast it changes (`rise`, `fall`, %/s) and leaves out changes
   too small to matter (`deadband`), as a fan that changes all the time is what one hears. Fans that may
   stop (`start`) do so once nothing was asked for in `stopAfter` seconds and it's `stopMargin` below target.

Where more air stops helping, a loop gets a ceiling (`max`): a die is limited by the way into its
heatsink, so its target can be out of reach, and the PID would go to full speed for nothing.

### When things go wrong

- A loop above its `critical` temperature puts its zone at `max` at once, until it's 3 K below.
- A loop without a reading for 5 s asks for the zone's `failsafe` duty. The other loops go on.
- On exit, however it happens (`ExecStopPost`), the zones get their `failsafe` duty, and the EC gets
  its fans back. systemd restarts the daemon if it hangs (watchdog).
- It stops for sleep, so that the EC has the fans meanwhile.
- With `manual` on, which pidfan needs, OpenLinkHub's own coolant protection doesn't set fan speeds any
  more. The `critical` of the coolant loops replaces it.

## Config

One JSON file per host in `configs/`, which `foxDen.services.pidfan` uses
(`nix/systems/x86_64-linux/<host>/pidfan.nix`). The fields are described in
`internal/control/{zone,pid}.go`. Sensors are `hwmon:CHIP/LABEL` (as in
`/sys/class/hwmon/*/{name,temp*_label}`; the highest if several match) and `openlinkhub:CHANNEL` (the
coolant for the pump, the air for a fan).

## Tuning

Done with recordings from December 2026, of steps of duty and load on both machines, fitted to a model
of two parts in series: a die that follows its power within seconds, and a heatsink or water loop behind
it. `cmd/pidfan/tuning_test.go` runs the real configs against these models at different loads, room
temperatures and airflows, so a change that swings, or leaves something hot, fails there.

What they showed:

- **fennec's coolant** has a time constant of many minutes, so a spike never reaches the radiator's fans.
  How much the fans matter is uncertain (two fits do equally well), so the loop is tuned for both.
- **fennec's pump** hardly matters: 2240 to 3080 rpm takes about 5% off what's between die and water. So
  the CPU only gets it to 80%, and more is for hot coolant.
- **fennec's case fans** seem to do nothing for two minutes. Over a quarter of an hour at their minimum the
  whole case warms up, though (SSD and VRMs by 8-10 K, the coolant by 3 K), and the radiator's fans have
  to make up for it. So the case also follows the coolant, without an integral: two of those on one
  temperature would fight over who does the work.
- Don't control the difference between the exhaust's and the intake's air there: it *grows* with more
  fan, as the intake's probe gets warm air without, so the loop would run away.
- **fennec's GPU** loops haven't been tuned with the GPU under load (75 W, not 400 W). They stop at 70%, as
  the GPU's own fans do most of the work.
- **capefox's EC** answers 4 s of full load every 15 s with 2300 rpm for good. The die is cool again
  after seconds without any fan, so pidfan leaves them off.
- **capefox at full load** (45 W) sits at 100°C even with the fans at their maximum. The CPU's loop
  stops at 70%, which by the model costs about 5 W (a tenth) of sustained power. Raise its `max` to 100
  to have that back.

How duty maps to speed on capefox wasn't measured, only what speeds do, so the tests allow for 40% less
and 50% more.

To change how loud a machine is, change a `target` (or a `max`), not the gains.

```sh
make test
go run ./cmd/pidfan --config configs/fennec.json --dry-run --trace   # what it would do now, touching nothing
journalctl -u pidfan                                                 # changes of 10% and more, and problems
```
