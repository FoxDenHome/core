# fox.run

The endless runner hiding in the rainbow on doridian.net (double-click the
rainbow, or long-press it), and the relay that lets people run it together.

- `web/`: the game, in TypeScript. The website package
  (`nix/packages/doridian-website`) type-checks it with `tsc` and bundles it
  with esbuild into `runner.js`.
- `cmd/foxrun-relay`, `internal/`: the relay (Go, standard library only),
  packaged as `nix/packages/foxrun-relay`. It runs beside the website, whose
  nginx proxies `/relay/` to it.

## The game (`web/src`)

| file | what |
| --- | --- |
| `main.ts` | opening the game from the rainbow, or from a `#fox.run/<room>` link |
| `game.ts` | a run from title screen to crash: state, camera, score, the room |
| `player.ts` | the fox's physics: running, jumping, dashing, power-ups |
| `world.ts` | the track generator, seeded |
| `track.ts` | pieces of track, roofs, and what stands on them |
| `render.ts`, `fox.ts`, `hud.ts` | drawing the world, the fox, the HUD |
| `themes.ts` | the pride flags the sun, trail and crystals cycle through |
| `net.ts` | the online room |
| `sound.ts` | the synthesised music and effects |
| `input.ts`, `prompt.ts`, `effects.ts`, `config.ts`, `util.ts` | the rest |

The track comes from a seed: `world.ts` draws everything that shapes it from
one seeded generator, in order, and nothing else may draw from it. The same
seed then builds the same track, relative to where the run starts.

## Themes

The game starts on a random theme, a pride flag, and moves on to another
every `THEME_EVERY` crystals (`config.ts`), showing its name at the top
right. The next is drawn at random from those not among the last
`THEME_GAP` shown (half of them), so none comes back too soon. To add one, add a
name and the flag's stripes, top first, in their real colours, to
`THEME_DEFS` in `themes.ts`. The game fits them to its night sky itself: the
sun and trail lift stripes too dark to see against it (black becomes a dark
grey), and the crystals, sparks and lettering use the colours lifted until
they read, without black and grey. A theme can set `sun` or `pieces` to pick
those colours by hand instead.

## Running together

A room's code is its seed: everyone in it runs the same track, each in their
own run, starting whenever they like and restarting when they crash. Each
player sends where their fox is ~15 times a second, as a distance into the
run, and the others draw it on their own copy of the track, behind the
track's edge, as if on a lane further back. Those off screen get an arrow at
the edge, and the roster at the top right lists everyone.

Speed rises with distance, so whoever leads is also fastest. Dashes are one
way back to them; the other is the slipstream: from `CATCHUP_FROM` behind the
leader, a fox runs at the leader's pace, up to `CATCHUP_SURGE` faster than
that at `CATCHUP_FULL` behind, and dashes harder (`config.ts`). It is no
easier: the track does not slow down for it.

The relay keeps no game state. A room is whoever is connected to
`/relay/<code>`; it passes each JSON object one of them sends to the others,
tagged with the sender's id (protocol in `internal/relay/relay.go`), and
limits rooms, players, message size and rate.

## Working on it

```sh
nix shell nixpkgs#typescript nixpkgs#esbuild
make test   # tsc, go vet, go test
make dev    # the site and the relay on http://localhost:8090
```

Open the site in two windows, join the same room (`o`), and race yourself.
