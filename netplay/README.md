# netplay

The online play server of the decomps' PC ports, at `netplay.doridian.net`
on icefox (`nix/systems/x86_64-linux/icefox/netplay.nix`). It's one Go
binary, `foxden-netplay`, built from the standard library alone:

- **Signaling** (`internal/signal`): a WebRTC signaling server that speaks
  [matchbox](https://github.com/johanhelsing/matchbox)'s protocol, the one
  all the ports use. It serves every game at once, by path:
  `wss://netplay.doridian.net/<game>/<room>`. The players find each other
  here; their game traffic then goes peer to peer, not through this server.
- **STUN** (`internal/stun`): binding requests on UDP 3478, so the peers can
  learn their public addresses. It does no TURN: players behind a strict NAT
  (symmetric NAT, a firewall that lets no direct connection through) still
  can't connect.
- **TerranDomain's meeting server** (`internal/meet`): the port of Empire
  Earth has a protocol of its own (its `docs/NETWORK.md`, "Over the
  internet"). The server has the list of open games and tells a guest and a
  host each other's address. Where those two can't reach each other, and
  for browsers, their game traffic goes **through this server**: at most
  128 KB a second for each guest each way, and under 1 KB in a quiet game of
  two. The game's programs use UDP 33335, its page `wss://netplay.doridian.net/terrandomain`
  with one datagram in each message. `internal/meet` is a copy of
  TerranDomain's `server/internal/meet`: change it there, where it's tested
  with the game, and copy it here.

## The games

| game | path | topology | the port's own server |
| --- | --- | --- | --- |
| Bomberman 64 (Fuse64) | `/fuse64` | mesh | `matchbox_server`, `port/tools/signal_server.py` |
| Steel Reign (FutureTankSR) | `/futuretanksr` | mesh | `port/tools/signal_server.py` |
| Future Cop: L.A.P.D. (MechaJudgeLA) | `/mechajudgela` | mesh | `port/tools/signal_server.py` |
| Mega Bomberman (MegaFuse) | `/megafuse` | star | `megafuse-server` (`crates/server`) |
| Holiday Island (VacationDestination) | `/vacationdestination` | star | `vacationdestination-server` (`crates/server`) |

- **Mesh**: `matchbox_server`'s rooms. Each peer hears of the ones who
  come after it and may signal anyone in the room.
- **Star**: the topology of MegaFuse's and VacationDestination's own
  servers. The host connects to `<room>~host`, the clients to `<room>`. The
  host hears of every client, and each client hears of the host only. A
  client that comes before the host waits for it. A second host is turned
  away, and when the host leaves, its clients stay for a new one.

The same room name in two games is two rooms. A game is added in
`signal.DefaultGames`, or with `-games GAME=mesh|star,...`.

Each port takes the server's address and appends `/<room>`:

```sh
fuse64 --netplay room=ABCDE,server=wss://netplay.doridian.net/fuse64,ice=stun:netplay.doridian.net:3478 ROM
mechajudgela --netplay host --net-server wss://netplay.doridian.net/mechajudgela --net-ice stun:netplay.doridian.net:3478 DISC
megafuse ROM --host ROOM --signal wss://netplay.doridian.net/megafuse --stun stun:netplay.doridian.net:3478
vacationdestination --join=island --signal=wss://netplay.doridian.net/vacationdestination \
  --stun=stun:netplay.doridian.net:3478
```

The browser builds take the same values (`?server=` or `?signal=`, and
`?stun=`). The pages are served over HTTPS, so they need `wss://`.

## Limits

These are the defaults, set by flags. There are 1024 connections in all and
32 from one address; nginx's `X-Real-IP` gives the address, and the server
trusts it only from loopback. A room holds 32 peers, and a message is at most
64 KiB. A peer may send 20 messages a second, in bursts of up to 200. A peer
that sends more is disconnected, and so is one that reads too slowly to keep
up. A connection idle for 60 s is closed (matchbox's peers send `KeepAlive`
every 10 s).

## Building and testing

```sh
make          # bin/foxden-netplay
make test     # go vet + go test
make run      # ws://127.0.0.1:3536/GAME/ROOM, STUN on 127.0.0.1:3478, TerranDomain's games on :33335
```

The ports' own clients were checked against this server as well: two native
Fuse64 peers (a mesh room, with this server's STUN) played a match with the
same hashes, and VacationDestination's `crates/net/tests/matchbox.rs`
connection test passed with this server in place of its own (a host, two
clients, a second host turned away, messages both ways, a client leaving).
