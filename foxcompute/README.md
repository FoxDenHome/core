# foxcompute

Which machines there are for Claude's agents to work on, who is using them, and an
approval step for renting more.

- `foxcompute-agent` runs on every host (and on rented servers) and reports hardware and
  load every 15 seconds. It has no rights, and only makes outgoing requests.
- `foxcompute-logins` runs as root on every host (and on rented servers), and makes the logins for claims.
- `foxcompute-hub` runs on islandfox at <https://compute.foxden.network>:
  - `/` is the admin page, behind the Kanidm login (`superadmins`): approve servers, switch
    machines on and off, describe them, set what they keep for themselves and quiet hours, end claims, add and delete machines, make tokens,
    and see [how busy they were](#usage) and how much of their requests claims used.
  - `/mcp` is the MCP server for agents, with a token from the admin page.
  - `/v1/` is the same as an [HTTP API](#http-api) for scripts, with the same tokens.
  - `/agent/` takes the machines' reports, and hands out the agent and its installer.

The admin page and the rest are two listeners, so a token can never reach the API that
approves things.

## Connecting Claude or Codex

Make a token on the admin page (one per computer is enough), and run the command
it shows for Claude Code or for Codex (which writes to `~/.codex/config.toml`). The server's
instructions tell the agent how to use it; there's nothing to add to a `CLAUDE.md` or
`AGENTS.md`, unless you want it used without being asked.

## Claiming a machine by hand

`claim.py` (Python, stdlib only, needs `ssh`) claims a part of a machine and opens an SSH session there:

```sh
./claim.py --cpu 8 --ram 16 --time 2h          # a shell on the best machine
./claim.py --cpu 4 --ram 8 --gpu --node bengalfox
./claim.py --cpu 16 --ram 32 -- nix build ...  # a command instead
./claim.py --os macos                          # on a Mac, see below for what is different there
./claim.py --untrusted                         # for code you don't trust: internet, but no LAN
```

It takes a token from the admin page, in `~/.config/foxcompute/token` or `$FOXCOMPUTE_TOKEN`.
The SSH key is made for the claim and thrown away; `--key ~/.ssh/id_ed25519.pub` uses one of
yours. If there's no room it waits (`--no-queue` doesn't). `--help` has the rest.

**Leaving the session releases the claim, and deletes everything there.** If only the
connection is lost, it offers to connect again. It doesn't renew the claim.

## HTTP API

Everything agents can do over MCP is also at `/v1/` as plain HTTP with JSON:

```sh
curl https://compute.foxden.network/v1/compute -H "Authorization: Bearer $TOKEN"
```

The documentation is at <https://compute.foxden.network/v1/docs>, and as OpenAPI 3.1 at
`/v1/openapi.json`; neither needs a token. Both are made from the list of operations in
`internal/hub/mcp.go`, which makes the MCP tools, too, so an operation added there is in all
of them. Approving servers and the other things of the admin page aren't in the API on
purpose: they need a person's login.

## Adding a machine that doesn't run NixOS

Our NixOS hosts have the agent already. For any other Linux with systemd (247 or newer),
open "Add or update a machine" on the admin page, press "Add a machine" and run the command it shows:

```sh
curl -fsSL https://compute.foxden.network/agent/install.sh | FOXCOMPUTE_TOKEN=... sudo --preserve-env=FOXCOMPUTE_TOKEN bash
```

The first time, it says what it is going to do, and does nothing until that is confirmed at the terminal.
It asks whether agents may run work there; if not, the machine is only listed. Without
`FOXCOMPUTE_TOKEN`, it asks for the token, too.

To update everything, run it again; `curl ... | sudo bash` is enough then (the admin page
shows it under "Add or update a machine"). It uses the answers from before without
asking anything, keeps what was edited in `/etc/foxcompute/meta.json`, and leaves running
claims alone. `... | sudo bash -s -- --reconfigure` asks again (and writes a new
`meta.json`), `--uninstall` removes it (but not Nix).

**Delete machine** (behind the cog on the admin page) makes the hub forget a machine, with its token and claims; it
does nothing on the machine itself. Without that, one that is gone stays listed for 30 days.
A machine that uses the token our machines share has to be offline first.

If agents may work there, it installs Nix (the version our hosts have, with the same
nixpkgs), and sets up the same [logins](#logins) as on NixOS: the users, the slice,
`foxcompute-logins`, and an SSH server from nixpkgs. It opens their ports (2301 to 2316) in
ufw or firewalld; any other firewall has to let them through, too. Where Nix was there
before and only a group may use it (`nix-users`, with Ubuntu's own package), the users
join that group.

For a startup script of a server you make yourself, without questions:

```sh
curl -fsSL https://compute.foxden.network/agent/install.sh | FOXCOMPUTE_TOKEN=... bash -s -- --unattended [ADDRESS]
```

ADDRESS is where agents reach it. If left out, it is the full host name, or the IP address
if it has none (which is also what the installer offers when it asks). Behind NAT that is a
private address. If the logins can't be set up,
the machine is only listed.

The token becomes that of the first machine that reports with it, by its host name, and
works for no other from then on. It can't take the name of a machine that is online; one
that is offline may have been set up anew, and its old token stops working then. Revoking it
on the admin page takes the machine offline. The NixOS hosts share one instead
(`nix/secrets/foxcompute-agent.yaml`), which can report as any of our machines, so don't put
that one anywhere else. A machine that was installed with it gets its own by running a
new command from the admin page there, a minute after `systemctl stop foxcompute-agent`. (Servers the hub rents get a token of their own, too.)

### Macs

The same command works on a Mac with Apple silicon, where `install.sh` hands over to
`internal/hub/install-macos.sh`. It asks whether agents may work there, too; if not, the Mac is only listed. One
that was added before there were claims on Macs stays that way until it is asked again:

```sh
curl -fsSL https://compute.foxden.network/agent/install.sh | sudo bash -s -- --reconfigure
```

Claims have an `os`, which is `linux` if left out, so that nothing made for Linux ever lands on a Mac:

```sh
./claim.py --os macos -- xcodebuild -version
```

A claim is a user there, too (`foxcompute-1` to `foxcompute-8`, on the ports 2301 to 2308), on macOS itself, with
the Mac's Xcode and Homebrew. Its SSH server is a job in the launchd domain of that user (`internal/logins/launchd.go`).
Its home is a disk image of its own, which takes at most 200 GB.

macOS protects the homes of all users, even from root, so `foxcompute-logins` needs **Full Disk Access** to give the next
claim a new one. Only a person can allow that, in System Settings, which the installer opens; until then the
Mac is only listed. Claims don't get it: launchd starts their SSH servers. The installer signs the program under a fixed
name, so that this still holds after an update. Taking it away ends the claims at the next start of the service.

When the claim ends, everything the user runs is killed, disk images it attached are detached, and its home and what it
has in `/tmp` and the like are deleted. If it had attached any, macOS may tell whoever sits there that a disk was not
ejected properly.

A new home has nothing but the lists that tell Xcode which simulators go with its SDK, from whoever uses Xcode on that
Mac: without them, `xcodebuild` finds no simulator that is newer than the SDK.

macOS has no cgroups and namespaces, so this is weaker than on Linux:

- **CPU isn't limited.** Claims only have a lower priority than what else runs (`nice` 10).
- **Memory is only looked at every 5 seconds.** The biggest process of a claim that is over its limit is killed
  then. What it allocates in between can make the Mac swap.
- **Only permissions of files keep claims from the rest.** They can read what is open to all users, and see all
  processes with their arguments. The users aren't in `staff`, which homes are open to. The installer says which homes,
  volumes and apps are open anyway.
- What macOS keeps even from root, such as some of what its services put into the user's directory in `/var/folders`,
  stays there for the next claim with the same number. The log says so.
- They reach the Mac's `localhost`, and there are no untrusted claims.
- The GPU is there for all of them, whether they asked for it or not.
- There is no desktop session, so tests of a Mac app's UI don't work, and no identity to sign with.

A Mac that takes claims [doesn't go to sleep by itself](#sleep) if it is plugged in (`caffeinate`). With the lid closed it
still does. While it sleeps, it is shown as offline. On battery it takes no new claims.

The agent runs under launchd (`network.foxden.foxcompute-agent`, log in `/var/log/foxcompute-agent.log`), as
`_foxcompute`, or `nobody` on a Mac that is only listed, and reads what macOS's own tools print
(`internal/collect/mac.go`). `network.foxden.foxcompute-logins` makes the logins, as root (log in
`/var/log/foxcompute-logins.log`). Everything of claims is in `/opt/foxcompute`.

Our own Macs get all of this from nix-darwin instead (`nix/modules/darwin/foxcompute.nix`), with the same users, ports and
directories, so change both. There the agent runs as `foxcompute-agent`, the services are called `org.nixos.foxcompute-*`,
and a person has to allow `/usr/local/bin/foxcompute-logins` Full Disk Access once (`README.md` of the repository, Macs).

`make test-macos` tests the logins on the Mac it runs on, with a user of its own that it removes again. It needs root,
and isn't in CI: run it after changes to `launchd.go` or `install-macos.sh`.
macOS has bash 3.2, so test changes to `install-macos.sh` with that, and to the start of `install.sh`, too.

## Claims

A claim has a request and a limit, for threads and for memory:

- The **request** (`threads`, `memory_gb`) is what the agent expects to use. It is reserved:
  the requests of all claims together never go beyond what the machine offers.
- The **limit** (`limit_threads`, `limit_memory_gb`) is the most it may use. It reserves
  nothing, so limits can add up to more than there is. Left out, they are 1.5 times the
  threads and 1.25 times the memory requested.

Requests and limits are shown to other agents and on the admin page.

A claim lasts for up to 24 hours at a time. The hub picks the machine (fast, new and idle ones first, scaled by the machine's **Priority** on the admin page), or queues the
claim for up to 12 hours. A claim that fits is not held up by an older one that doesn't.

What a machine keeps for its own services, and claims can't have, is set on the admin page
(the cog, **Kept for itself**) and kept by the hub. Until someone does, that is a quarter of it, up to 2 threads
and 8 GB, and nothing on rented servers. Raising it takes nothing from claims that are on the
machine already: they keep what they requested. Memory that isn't free right now can't be
claimed either, whatever the reserve is, unless it is claims that use it beyond their requests.

What is beyond the request is only there while nobody else needs it:

- **CPU**: up to the limit while the CPU has nothing else to do. When claims compete, each
  gets a share by the threads it requested (`CPUWeight`), and all of them come after the
  machine's own services.
- **Memory**: up to the limit, but nothing that another claim requested. The hub works that
  out, and it changes as claims come and go: when a new claim needs the memory, the limit
  drops, and a claim that is over it has its biggest process killed as soon as it allocates
  anything more. Claims can't swap.
- If several claims go beyond their requests at once, all of them together still can't use more
  than the machine offers (`MemoryMax` of `foxcompute.slice`), so its reserve is safe. The
  kernel then kills a process, and `OOMScoreAdjust` makes that one of a claim beyond its
  request. It looks at single processes, so a claim of many small ones can get away with it
  at the cost of one with a big process: that is the price of limits that add up to more than there is.

### Announced work

An agent that works on the machine it is on doesn't need a login there, least of all on its user's
own PC: `announce_local_work` (`POST /v1/announcements`) only says what it is going to use. It then
runs its work right there, as the user it is. Such a claim is **only accounting**:

- It is shown like any other, to agents, on the admin page and in the usage, as `local`.
- New claims get only what it leaves, and those on the machine can't go beyond their requests into
  its memory.
- It has no login, and nothing holds it to what it said, or stops it when it ends.
- It is never queued or refused, also not on machines that are disabled, in quiet hours or only listed: the hub couldn't keep the work from running. If there is no room, or someone has the
  machine for themselves, the answer says so.

A claim is still the better way on a machine that several people's agents share, or for work
that has to be kept in its limits.

### Other architectures

`emulated_archs` of a machine's CPU are the architectures it can emulate: those with an enabled entry in
`binfmt_misc` that works in containers, too (flag `F`). A claim with `runs_arch` gets a machine
that runs programs of that architecture, preferably without emulation; `arch` is only about the CPU itself.
Rented servers get `qemu-user-static`, so `search_offers` knows `runs_arch`, too.

## Logins

This is how it works on Linux; [Macs](#macs) differ. A claim comes with a login made for it, on every machine: `ssh -p 2300+N foxcompute-N@host`.
It takes the SSH keys that `sshUsers` have in Kanidm, and the `ssh_key` given with the claim.
Its host key is made for the claim, too, so it never matches the host's SSHFP records: use the
command and the `known_hosts` line from the hub, which turn that check off (`VerifyHostKeyDNS=no`)
and check the key under the claim's ID (`HostKeyAlias`) instead.

- The user is one of a pool (`foxDen.services.foxcompute-agent.logins`), with subordinate
  UIDs for rootless containers. The home is empty, and on `/nix`, as `/` is in memory.
- The SSH server is a unit of its own that runs as that user. All that is started over it
  stays in the unit, which has the [claim's limits](#claims).
- The units are in `foxcompute.slice`, next to `system.slice` and `user.slice`, with
  `CPUWeight=idle`: they only get CPU time nothing else wants. (`nice` can't do that, it only
  counts within a cgroup.) They are also last for the disk, where it has an I/O scheduler,
  and the first to be killed if memory runs out.
- Only a claim that asked for it (`gpu`) can use GPUs: all of the machine's, which it shares
  with other claims that did. For the others their devices are hidden, and blocked for the
  whole unit (`DevicePolicy=closed`), except for a few like `/dev/kvm` and `/dev/fuse`. So is what makes
  programs load NVIDIA's EGL library, which crashes without them; they get Mesa's instead.
- The machine [doesn't sleep](#sleep) while there are claims on it, or it could take some.
- When the claim ends, by itself, or on the admin page, the unit is stopped,
  which kills everything in it, and the home, `/tmp` and `/dev/shm` are deleted. The host
  does that on time even if the hub can't be reached.

The hub hands out the logins; the agent fetches them (`/agent/orders`) and writes them to a
file, and `foxcompute-logins` checks and carries them out, and reports the new host key
back the same way. Restarts and deploys don't touch running claims; a reboot kills what
runs, but keeps the home.

A claim gets what builds, tests, containers and VMs need, and as little else as possible:

- It can read the system and `/nix/store`, and write only to its home, `/tmp` and `/dev/shm`.
  `/home`, `/mnt`, `/media`, `/srv` and `/boot` are hidden, and on NixOS all of `/var/lib`,
  `/var/log`, `/var/cache` and `/nix/persist`, too.
- The sockets of D-Bus, systemd, Docker, Podman, libvirt and the like are hidden.
- Only the [devices](internal/logins/systemd.go) named there work, for claims with a GPU, too.
- On NixOS it can't see others' processes, has no setuid programs besides `newuidmap` and
  `newgidmap`, and no rare kinds of sockets.
- Not used, as they break rootless containers, 32-bit programs, JITs or debuggers: `NoNewPrivileges`,
  `PrivateUsers`, `RestrictNamespaces`, `ProtectKernelTunables`, `SystemCallArchitectures`,
  `MemoryDenyWriteExecute`, `LockPersonality`.

What it doesn't do:

- Claims share the host's network: they reach what listens on its `localhost`, and all
  the LAN that it does. For code you don't trust, make them [untrusted](#untrusted-claims).
- All of them share its kernel, and user namespaces, `/dev/kvm` and GPU drivers are a lot of
  it to attack. Run what may be hostile in a VM in an untrusted claim.
- The disk space a claim uses has no limit.
- Agents can still log in as you, if they have your SSH key. They are told not to.
- Nix builds run in the Nix daemon: limited to the claim's threads, but neither to its memory
  nor to idle CPU time.

On machines without NixOS, `internal/hub/install.sh` sets up what `foxcompute-logins.nix`
does here, so change both. A machine that makes no logins can't be claimed.

`nix build ./nix#foxcompute.tests.logins -L` tests all of it in a VM (needs KVM, not in CI).

## Sleep

`foxcompute-logins` holds a `sleep` lock (`systemd-inhibit --list` shows it), so that the machine
neither suspends nor hibernates, while

- it has claims on it, also those only announced with `announce_local_work`, or
- it is available for new ones: not [disabled, in quiet hours](#switching-machines-off-and-quiet-hours),
  on battery or low on it. Being full doesn't matter.

The screen still turns off. The lock goes when neither is the case any more. Without the hub, claims
still end on time, and a machine that was only available may sleep after 5 to 10 minutes, such as
a laptop away from home. `systemctl suspend -i` sleeps anyway.

A laptop on battery may sleep despite claims, so that it does when it is unplugged and closed, and can
hibernate before it is empty. Machines that are only listed aren't kept awake.

## Untrusted claims

A claim with `untrusted` (`claim.py --untrusted`) has the internet, but neither the LAN nor
the host's `localhost`:

- It has a network namespace of its own. [pasta](https://passt.top) carries its connections
  out, in a unit whose `IPAddressDeny` drops what goes to private addresses or the host's own.
  It is IPv4 only, with public resolvers, so it doesn't see names of the LAN.
- SSH comes in through `systemd-socket-proxyd`, so logging in works as for any claim.
- Of `/run` it only has what it needs, and so no sockets of the host's services.
- It can't use the host's Nix daemon, whose fixed-output builds have the host's network.
  `nix` uses a store in its home instead, and builds count towards the claim's limits.
- If the network can't be made, or the kernel doesn't filter, there is no login. The hub only hands
  one out once the machine confirms that it is untrusted.

Only NixOS hosts can do this. Other machines, rented servers too, don't get these claims.
The admin page can switch them off for a host (the cog, **Untrusted code**), as it is for icefox, whose
services have public addresses that such a claim would reach. At home, it can still reach what everyone on
the internet can reach there.

## Describing machines

What agents should know about a machine (what it is good for, that someone sits at it) is
written on the admin page (the cog, **Description**) and kept by the hub. The machines' own config has
no say in it. A rented server shows what it was rented for until someone writes something else.

## Switching machines off, and quiet hours

Both are set per machine on the admin page, and kept by the hub:

- **The switch** disables a machine, which keeps it from getting new claims. Every machine that makes logins
  takes them until then; the machines' own config has no say in it.
- **Quiet hours** are for machines that someone sleeps next to: times during which it
  takes no new claims, on all or some weekdays, in the time zone of the browser they were
  set in. A claim that wouldn't be done before they start waits until they are over, and
  one that runs can't be renewed beyond their start.

Either way, claims that are on the machine already go on until the end they had, but can't
be renewed while it is closed. End them on the admin page if they have to stop now.

A laptop that runs on battery takes no new claims either, until it is plugged in, and neither
does one whose battery is below 30%, even while it is plugged in. It stays in the list, with a
warning. On Linux, a battery that says it is discharging doesn't count while the charger is
online, as Framework laptops say that at times when they are full. A MacBook whose battery was
taken out counts as a machine without one, although macOS still shows it, at 1%.

Whatever the reason a machine is unavailable for, being offline included, claims that are on it
already go on until the end they had, but can't be renewed until it is available again.

## Usage

A machine's card on the admin page has small graphs of its last hour. The graph button on it shows
how much CPU, memory and GPU everything on it used in the last hour to 30 days, what claims had
requested of that, and below, on the same time axis, the claims themselves. The agents' reports are
averaged over 2 minutes, and more for the longer times; the peaks are kept.

The **efficiency** of a claim is how much of the threads and memory it requested it used, on average
over its time. It is worked out for every report, and what a claim uses beyond its request doesn't
count, so a peak doesn't make up for idling. The graph button of a claim shows it over time. It is
measured from the cgroup of the claim's login, so it has none for [announced work](#announced-work),
and **builds of the Nix daemon aren't counted**: a claim that only runs `nix build` looks idle.

The hub keeps this for 30 days in `/var/lib/foxcompute/usage/`, a JSONL file a day, which it
only adds to. Claims go there a day after they end; until then they are in the state. A machine
that was deleted, or a rented server that is gone, is below the machines as "No longer listed" until
its 30 days are over.

## Renting servers

1. An agent searches the offers and asks for one, with a reason and a number of hours.
2. A mail goes to `mailTo`, and the request shows up on the admin page with what it costs
   at most.
3. Approving it checks the price and the limits (`foxDen.services.foxcompute.limits`)
   again, and rents it. The server gets Ubuntu, the SSH keys `sshUsers` have in Kanidm (as
   root), some build tools, and then runs `install.sh`. Agents get logins there as anywhere.
4. **When its time is up, the hub deletes the server with everything on it.** More time
   needs approval again. The agent that asked for it, or a person, can end it before.

The credentials go into `nix/secrets/foxcompute.yaml` (in `nix/`: `sops secrets/foxcompute.yaml`),
as lines of a systemd `EnvironmentFile`, so with the values in single quotes:

```sh
HETZNER_ROBOT_USER='...'
HETZNER_ROBOT_PASSWORD='...'
VULTR_API_KEY='...'
```

A provider without them can't be rented from; Vultr's offers can be searched without a key,
Hetzner's can't.

The hub finds its servers by a label, so that a crash or a lost answer never rents one
twice. A server with the label that belongs to no request is shown on the admin page,
but never deleted. Servers without the label are never touched.

Hetzner's prices include VAT and the IPv4 address, Vultr's are without tax.

### Hetzner

These are dedicated servers from the [server auction](https://www.hetzner.com/sb/), not the
standard ones, which all have a setup fee. They are rented over the
[Robot webservice](https://robot.hetzner.com/doc/webservice/en.html). Hetzner Cloud is something
else, with other accounts and API tokens, and isn't used.

- The user and password are those of the webservice, made in Robot under "Settings", "Web service
  and app settings", not those of the Robot account. **Ordering has to be allowed there, too.**
- Hetzner bills by the started hour from when it hands a server over, up to the monthly price.
  That can take from minutes to days after the order, so the time a server was asked for only
  starts then. An order can't be taken back: if it is ended before, the server is canceled as
  soon as it is there, and costs an hour.
- Deleting is a cancellation for "now". If Hetzner refuses that, the admin page says so and the hub keeps
  trying: look at it in Robot, as the server costs money until then.
- Robot has no labels. A server is ordered with an SSH key called `foxcompute-` and the
  request's ID, and gets the same as its name. Don't rename it in Robot, or the hub loses it.
- The servers come with only the rescue system. The hub logs in there over SSH (with that key, and
  only if the host key is the one Robot tells) and has `installimage` put Ubuntu on it
  (`internal/market/rescue.sh`), striped over all of its fastest disks: **they have no redundancy.**
  If that goes wrong, look at `/root/foxcompute/log` in the rescue system, as root.
- Robot only tells the CPU's name. `internal/market/cpus.go` knows how many threads they have; add
  new ones there, or searches for a number of threads don't find them.
- It takes 20 orders a day. After three failed logins it blocks our address for 10 minutes, so the
  hub waits for 15 after the first.

## Development

```sh
nix shell --inputs-from ../nix nixpkgs#typescript nixpkgs#esbuild
make test
make run    # admin page on http://127.0.0.1:8180, MCP on :8181, with an agent on this machine
```

The hub keeps its state in one JSON file, `/var/lib/foxcompute/state.json`, and the [usage](#usage) next to it.
