ngx_addon_name=foxindex
ngx_cargo_manifest=$ngx_addon_dir/crates/foxindex-module/Cargo.toml

# The vendored crates (nix/packages/foxindex), for this module's cargo call only: other
# Rust modules (nginx-acme) pass theirs in NGX_RUSTC_OPT
ngx_foxindex_rustc_opt=$NGX_RUSTC_OPT
if [ -f "$ngx_addon_dir/.cargo/config.toml" ]; then
    NGX_RUSTC_OPT="--config $ngx_addon_dir/.cargo/config.toml"
fi

# generate Makefile section for all the modules configured earlier

ngx_rust_make_modules

NGX_RUSTC_OPT=$ngx_foxindex_rustc_opt
