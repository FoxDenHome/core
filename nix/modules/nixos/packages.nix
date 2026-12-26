inputs@{
  nixpkgs,
  config,
  lib,
  systemArch,
  flakeInputs,
  build-gradle-application,
  ...
}:
let
  internalPackages = {
    "nixpkgs" = true;
    "impermanence" = true;
    "sops-nix" = true;
    "self" = true;
    # ~60 kernel variants; listing them in pkgs would evaluate every one on every host.
    # Workstations take theirs from the input directly (profiles/workstation/kernel.nix).
    "nix-cachyos-kernel" = true;
  };

  inputsWithoutInternal = lib.filterAttrs (
    name: value:
    let
      valType = if lib.isAttrs value then (value._type or null) else null;
    in
    valType == "flake" && !(internalPackages.${name} or false)
  ) flakeInputs;

  removeDefaultPackage = lib.filterAttrs (name: value: name != "default");
  addPackage = (
    mod:
    if (mod.packages or null) != null && (mod.packages.${systemArch} or null) != null then
      removeDefaultPackage mod.packages.${systemArch}
    else
      { }
  );

  nixPkgConfig = {
    allowUnfree = true;
    cudaSupport = config.foxDen.nvidia.enable;
    rocmSupport = config.foxDen.amdgpu.enable;
    # Deprecated libolm (side-channel issues) is still what nheko (workstations)
    # encrypts with; the flatpak bundles the same library
    permittedInsecurePackages = [ "olm-3.2.16" ];
  };

  pkgsConfig = {
    system = systemArch;
    config = nixPkgConfig;
    overlays = [
      build-gradle-application.overlays.default
      (final: prev: {
        # 0.15.0 emits SCSI verify/endurance metrics it never registers in
        # Describe(), so every scrape fails with a 500 once a SAS drive reports them
        prometheus-smartctl-exporter = prev.prometheus-smartctl-exporter.overrideAttrs (old: {
          patches = (old.patches or [ ]) ++ [
            ./services/monitoring/prometheus/smartctl-exporter-describe.patch
          ];
        });
        # cargo-setup-hook now forces system libs for every Rust build (AWS_LC_SYS_USE_SYSTEM,
        # a sentinel JEMALLOC_OVERRIDE, ...), which breaks tuwunel's aws-lc-sys and its
        # jevmalloc fork. Build them vendored, as before.
        matrix-tuwunel = prev.matrix-tuwunel.overrideAttrs {
          dontCargoUseSystemLibs = true;
        };
        # Date-dependent: near a month's end, the document added "1 month, 1 day ago"
        # falls inside "added:[-1 month to now]" once shifted to a timezone behind UTC
        paperless-ngx = prev.paperless-ngx.overrideAttrs (old: {
          disabledTests = (old.disabledTests or [ ]) ++ [
            "test_search_added_in_last_month_timezone_behind"
          ];
        });
        # leancrypto is built with -flto, so linking each of the static gnutls's tools optimizes
        # all of it again, with 7-9 GB of memory each at the same time. The static gnutls isn't on
        # cache.nixos.org, and only the static QEMU (preferStaticEmulators) needs it.
        gnutls =
          if prev.stdenv.hostPlatform.isStatic then
            prev.gnutls.override { withLeancrypto = false; }
          else
            prev.gnutls;
        # nixpkgs now checks that pname is the name in the Python metadata, which is
        # "deluge", not "deluge-gtk" (https://github.com/NixOS/nixpkgs/pull/607276)
        deluge = prev.deluge.overridePythonAttrs { pname = "deluge"; };
        # The same: nixpkgs renames the application (for binwalk) away from its metadata's name
        uefi-firmware-parser = prev.uefi-firmware-parser.overrideAttrs { pname = "uefi-firmware"; };
        # Starts a new Python and imports from it within 30 seconds, too short on a loaded builder.
        esphome-device-builder = prev.esphome-device-builder.overridePythonAttrs (old: {
          disabledTests = (old.disabledTests or [ ]) ++ [ "test_helpers_import_standalone" ];
        });
        # Qt 6.12's QList::append has more overloads, so `{ ..., {} }` (the {} could
        # be a QString or a QList) no longer picks one. Name the type instead.
        openterface-qt = prev.openterface-qt.overrideAttrs (old: {
          postPatch = (old.postPatch or "") + ''
            substituteInPlace video/firmware/FirmwareNetworkClient.cpp \
              --replace-fail 'candidates.append({ QStringLiteral("0"), parts[0], {} });' \
                'candidates.append(Candidate{ QStringLiteral("0"), parts[0], QString() });'
          '';
        });
        pythonPackagesExtensions = prev.pythonPackagesExtensions ++ [
          (pyFinal: pyPrev: {
            # Only the TypeError wording differs ("Expected str, got int" vs "must be str")
            pyopenjtalk-plus = pyPrev.pyopenjtalk-plus.overridePythonAttrs (old: {
              disabledTests = (old.disabledTests or [ ]) ++ [
                "test_run_njd_from_mecab_invalid_input_should_not_break_next_call"
              ];
            });
            # Doesn't build with flit-core 4 (https://github.com/NixOS/nixpkgs/pull/607160)
            hid-parser = pyPrev.hid-parser.override { flit-core = pyFinal.flit-core_3; };
            # Its aresponses pulls in pytest-asyncio 0.26, which doesn't work with pytest 9.2
            tesla-wall-connector = pyPrev.tesla-wall-connector.override {
              pytestCheckHook = pyFinal.pytest9_1CheckHook;
            };
          })
        ];
      })
      (
        final: prev:
        lib.optionalAttrs nixPkgConfig.rocmSupport {
          pythonPackagesExtensions = prev.pythonPackagesExtensions ++ [
            (pyFinal: pyPrev: {
              # Nothing here runs torch on the GPU (immich-ml uses onnxruntime/MIGraphX; paperless and
              # piper only pull torch in as a dependency). The ROCm build is not on cache.nixos.org and
              # needs an aotriton build that takes hours, so use the cached CPU one.
              torch = pyPrev.torch.override { rocmSupport = false; };
              # The python wheel only ships providers_shared, so the MIGraphX EP silently falls back to CPU
              onnxruntime = pyPrev.onnxruntime.overridePythonAttrs (old: {
                postInstall = (old.postInstall or "") + ''
                  ln -s ${final.onnxruntime}/lib/libonnxruntime_providers_migraphx.so \
                    $out/${pyFinal.python.sitePackages}/onnxruntime/capi/
                '';
              });
              # Waits 60 seconds for a new process to import torch, too short on a loaded builder.
              # Only here, as the unchanged one is on cache.nixos.org.
              sentence-transformers = pyPrev.sentence-transformers.overridePythonAttrs (old: {
                disabledTests = (old.disabledTests or [ ]) ++ [
                  "test_multi_process_worker_reports_encode_failure"
                ];
              });
              # OpenCV dnn and MIGraphX both register tensor_shape.proto in the shared libprotobuf,
              # which aborts the process when both are loaded (e.g. immich-machine-learning)
              opencv4 = pyPrev.opencv4.overrideAttrs (old: {
                buildInputs = lib.remove final.protobuf old.buildInputs;
                cmakeFlags =
                  lib.subtractLists [
                    (lib.cmakeBool "BUILD_PROTOBUF" false)
                    (lib.cmakeBool "PROTOBUF_UPDATE_FILES" true)
                  ] old.cmakeFlags
                  ++ [
                    (lib.cmakeBool "BUILD_PROTOBUF" true)
                    (lib.cmakeBool "PROTOBUF_UPDATE_FILES" false)
                  ];
              });
            })
          ];
        }
      )
    ];
  };

  # fetchpatch2 preprocessor adding an easy alias to just load nixpkgs PRs by ID
  fetchpatch2PreProc =
    patch:
    if lib.attrsets.hasAttr "pr" patch then
      (
        {
          url = "https://patch-diff.githubusercontent.com/raw/NixOS/nixpkgs/pull/${toString patch.pr}.patch";
        }
        // (lib.filterAttrs (name: value: name != "pr") patch)
      )
    else
      patch;

  mkPkgs =
    rawFlake: patches:
    let
      tempPkgs = import rawFlake {
        system = systemArch;
      };
      mkPatchFile =
        patch: if builtins.isPath patch then patch else tempPkgs.fetchpatch2 (fetchpatch2PreProc patch);
      processedFlake =
        if patches == [ ] then
          rawFlake
        else
          tempPkgs.applyPatches {
            src = tempPkgs.path;
            patches = map mkPatchFile patches;
          };
    in
    import processedFlake pkgsConfig;

  pkgs = mkPkgs nixpkgs [
    # opencv: fix cuda build (merged, not in nixos-unstable yet)
    # https://github.com/NixOS/nixpkgs/pull/607053
    {
      url = "https://github.com/NixOS/nixpkgs/commit/0e302ec8f3f57a2fe0aeaebab0293650490f1c69.patch?full_index=1";
      hash = "sha256-iaSy56L3O7U0L6vnT5sZGJCY6657WiD1p3iCbPPhGAo=";
    }
    # llama-cpp: fix vulkan build with prefetch shaderc deps
    # https://github.com/NixOS/nixpkgs/pull/605331
    {
      url = "https://github.com/NixOS/nixpkgs/commit/8ca15565be41860d17b9ff78c23c6c5a569f14fb.patch?full_index=1";
      hash = "sha256-Em/i3Ng6EkymUCy+X+jq4EgAB4qq9bRaOjsEPJjJ3wA=";
    }
    # platformio: its marshmallow 3 doesn't build with flit-core 4, and it works with 4
    # https://github.com/NixOS/nixpkgs/pull/607168
    {
      url = "https://github.com/NixOS/nixpkgs/commit/085a0d222003cf0adb420f7db7cdb42c356f5910.patch?full_index=1";
      hash = "sha256-AwjZiEqO5gooMAzGCL/tVRQQbrH9f58PUKntG4i9bc8=";
    }
  ];

  localPackages = lib.attrsets.genAttrs (lib.attrNames (builtins.readDir ../../packages)) (
    name: import ../../packages/${name}/package.nix (inputs // { inherit pkgs; })
  );
in
{
  imports = [
    nixpkgs.nixosModules.readOnlyPkgs
  ];

  config.nixpkgs.pkgs = lib.mergeAttrsList (
    [
      pkgs
      {
        config = nixPkgConfig;
      }
      localPackages
    ]
    ++ (map addPackage (lib.attrValues inputsWithoutInternal))
  );

  config.home-manager.useGlobalPkgs = true;
}
