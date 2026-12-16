# Fuzz targets

For the parsers that take input across a trust boundary:

| Target | Input | Parsed by |
|---|---|---|
| `helper_request` | length-prefixed postcard frame (plus the reply) | `plsrdp-helper` (root), `plsrdpd` |
| `agent_messages` | registry packets, both directions | `plsrdpd`, `plsrdp-agent` |
| `rdcleanpath_request` | the first WebSocket message, unauthenticated | `plsrdpd`'s gateway |

They are not part of CI. Run them from the dev shell. nixpkgs' rustc is
stable, so `RUSTC_BOOTSTRAP=1` unlocks the flags cargo-fuzz needs, and its stable
toolchain ships no sanitizer runtimes; the code is safe Rust, so `--sanitizer none`
still finds panics, overflows and runaway allocations:

```sh
cd fuzz
RUSTC_BOOTSTRAP=1 nix develop ../../nix#plsrdp -c cargo fuzz run helper_request --sanitizer none -- -max_total_time=300
```

Crashes are written to `fuzz/artifacts/<target>/`; reproduce one with
`cargo fuzz run <target> --sanitizer none <file>`.
