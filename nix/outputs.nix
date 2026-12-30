inputs@{
  nixpkgs,
  home-manager,
  nix-darwin,
  crane,
  self,
  ...
}:
let
  isNixFile =
    path: nixpkgs.lib.filesystem.pathIsRegularFile path && nixpkgs.lib.strings.hasSuffix ".nix" path;

  mkRelPath = root: path: nixpkgs.lib.strings.removePrefix (toString root + "/") (toString path);

  mkModuleList = (
    dir: (nixpkgs.lib.filter isNixFile (nixpkgs.lib.filesystem.listFilesRecursive dir))
  );

  allLibs = {
    inherit foxDenLib;
    flakeInputs = inputs;
    hostSystem = builtins.currentSystem;
  }
  // (nixpkgs.lib.filterAttrs (name: value: name != "self") inputs);

  tryEvalOrEmpty = (
    val:
    let
      eval = (builtins.tryEval val);
    in
    if eval.success then eval.value else { }
  );

  mkModuleAttrSet = (
    dir:
    let
      loadedMods = map (
        path:
        let
          nameRaw = nixpkgs.lib.strings.removeSuffix ".nix" (mkRelPath dir path);
        in
        {
          name = nixpkgs.lib.strings.removeSuffix "/main" nameRaw;
          value = import path allLibs;
        }
      ) (mkModuleList dir);
    in
    {
      nested = (
        nixpkgs.lib.attrsets.updateManyAttrsByPath (map (
          { name, value }:
          {
            path = (nixpkgs.lib.strings.splitString "/" name);
            update = old: (tryEvalOrEmpty old) // value;
          }
        ) loadedMods) { }
      );

      flat = nixpkgs.lib.attrsets.listToAttrs loadedMods;
    }
  );

  foxDenLibsRaw = mkModuleAttrSet ./modules/lib;
  foxDenLib = foxDenLibsRaw.nested;

  modules =
    (mkModuleList ./modules/nixos)
    ++ (nixpkgs.lib.filter (mod: mod != null) (
      map (mod: mod.nixosModule or null) (nixpkgs.lib.attrsets.attrValues foxDenLibsRaw.flat)
    ));

  systemModules = mkModuleList ./systems;
  systemInfos = map (
    path:
    let
      relPath = mkRelPath ./systems path;
      splitPath = nixpkgs.lib.strings.splitString "/" relPath;
    in
    rec {
      system = builtins.elemAt splitPath 0;
      name = builtins.elemAt splitPath 1;
      path = "${system}/${name}/";
    }
  ) systemModules;

  systems = map (info: {
    inherit (info) name system;
    modules = nixpkgs.lib.filter (
      mod:
      let
        relPath = mkRelPath ./systems mod;
      in
      nixpkgs.lib.strings.hasPrefix info.path relPath
    ) systemModules;
  }) systemInfos;

  ipReverses = foxDenLib.global.hosts.getIPReverses globalConfigurations;
  dns = foxDenLib.global.dns.mkConfig globalConfigurations;
  foxIngress = foxDenLib.global.foxingress.make globalConfigurations;
  foxMail = foxDenLib.global.foxmail.make globalConfigurations;
  dhcp = foxDenLib.global.dhcp.make globalConfigurations;
  firewall = foxDenLib.global.firewall.make globalConfigurations;
  kanidm = foxDenLib.global.kanidm.mkConfig globalConfigurations;
  kerberos = foxDenLib.global.kerberos.mkConfig globalConfigurations;
  launcher = foxDenLib.global.launcher.mkConfig globalConfigurations;
  sshHostDnsNames = foxDenLib.global.ssh.sshHostDnsNames globalConfigurations;
  routers = foxDenLib.routers.mkConfig;

  mkSystemArgs = system: {
    specialArgs = allLibs // {
      systemArch = system.system;
      hostName = system.name;
      inherit
        dhcp
        firewall
        kanidm
        kerberos
        launcher
        dns
        ipReverses
        foxIngress
        foxMail
        ;
    };
    modules = [
      (
        { ... }:
        {
          config.networking.hostName = system.name;
          config.sops.defaultSopsFile = ./secrets/${system.name}.yaml;
        }
      )
    ]
    ++ system.modules
    ++ modules;
  };

  mkSystemConfig = system: {
    name = system.name;
    value = nixpkgs.lib.nixosSystem (mkSystemArgs system);
  };

  isDarwin = system: nixpkgs.lib.strings.hasSuffix "-darwin" system.system;

  nixosConfigurations = nixpkgs.lib.attrsets.listToAttrs (
    map mkSystemConfig (nixpkgs.lib.filter (system: !isDarwin system) systems)
  );

  # Macs, with nix-darwin and the modules in modules/darwin. They aren't part of the
  # global config (their options aren't the same): their DNS, DHCP and firewall rules
  # are in landevices/.
  darwinModules = mkModuleList ./modules/darwin;
  darwinConfigurations = nixpkgs.lib.attrsets.listToAttrs (
    map (system: {
      name = system.name;
      value = nix-darwin.lib.darwinSystem {
        specialArgs = allLibs // {
          systemArch = system.system;
          hostName = system.name;
        };
        modules = [
          {
            nixpkgs.hostPlatform = system.system;
            networking.hostName = system.name;
            sops.defaultSopsFile = ./secrets/${system.name}.yaml;
          }
        ]
        ++ system.modules
        ++ darwinModules;
      };
    }) (nixpkgs.lib.filter isDarwin systems)
  );

  # The devices on the network that don't run NixOS, and the DNS, firewall rules, ...
  # that belong to no host. Evaluated like a host, so it can use every foxDen option,
  # but only for the global config: there is no system to build, so it's not in the
  # flake's nixosConfigurations.
  landevices = nixpkgs.lib.nixosSystem (mkSystemArgs {
    name = "landevices";
    system = "x86_64-linux";
    modules = mkModuleList ./landevices;
  });

  # What the global config (DNS, DHCP, firewall, ...) is made from
  globalConfigurations = nixosConfigurations // {
    inherit landevices;
  };

  projectPackages =
    let
      pkgs = nixpkgs.legacyPackages.x86_64-linux;
    in
    nixpkgs.lib.genAttrs
      [
        "foxcast"
        "foxcaves"
        "foxcompute"
        "foxindex"
        "netcmdr"
        "nixieclock"
        "plscam360"
        "plsrdp"
        "sheetfox"
      ]
      (
        name:
        import ./packages/${name}/package.nix {
          inherit pkgs crane;
          inherit (pkgs) lib;
        }
      );

  # Kept out of nixosConfigurations so deploys don't see it
  mkInstaller =
    system:
    nixpkgs.lib.nixosSystem {
      inherit system;
      modules = [
        home-manager.nixosModules.home-manager
        ./installer
      ];
    };
in
{
  inherit nixosConfigurations darwinConfigurations;
  installer = {
    x86_64-linux = mkInstaller "x86_64-linux";
    # foxden-install in a VM with each host's disks (installer/foxden-install/tests.nix)
    tests = nixpkgs.lib.mapAttrs (
      _: system:
      import ./installer/foxden-install/tests.nix {
        pkgs = nixpkgs.legacyPackages.x86_64-linux;
        inherit (system.config.foxDen.install) manifest;
        ukiModule = ./modules/nixos/boot/uki.nix;
      }
    ) nixosConfigurations;
  };
  dns = {
    attrset = dns;
    json = builtins.toFile "dns.json" (builtins.toJSON dns);
  };
  ipReverses = {
    attrset = ipReverses;
    json = builtins.toFile "ipReverses.json" (builtins.toJSON ipReverses);
  };
  launcher = {
    attrset = launcher;
    json = builtins.toFile "launcher.json" (builtins.toJSON launcher);
  };
  sshHostDnsNames = {
    attrset = sshHostDnsNames;
    json = builtins.toFile "sshHostDnsNames.json" (builtins.toJSON sshHostDnsNames);
  };
  routers = {
    attrset = routers;
    json = builtins.toFile "routers.json" (builtins.toJSON routers);
  };
  foxIngress = {
    attrset = foxIngress;
    json = nixpkgs.lib.attrsets.mapAttrs (
      name: cfg: builtins.toFile "foxIngress.json" (builtins.toJSON cfg)
    ) foxIngress;
  };
  foxMail = {
    attrset = foxMail;
    json = nixpkgs.lib.attrsets.mapAttrs (
      name: cfg: builtins.toFile "foxMail.json" (builtins.toJSON cfg)
    ) foxMail;
  };
  dhcp = {
    attrset = dhcp;
    json = nixpkgs.lib.attrsets.mapAttrs (
      name: cfg: builtins.toFile "dhcp.json" (builtins.toJSON cfg)
    ) dhcp;
  };
  firewall = {
    attrset = firewall;
    json = nixpkgs.lib.attrsets.mapAttrs (
      name: cfg: builtins.toFile "firewall.json" (builtins.toJSON cfg)
    ) firewall;
  };

  # The apps on the UniFi console, deployed by unifi/unifi.py (modules/lib/udm.nix)
  udmApps = foxDenLib.udm.make {
    inherit (landevices.config.foxDen.hosts) hosts;
    snmpCommunity = landevices.config.lib.foxDen.snmp.ro;
    foxIngressCfg = foxIngress.router;
    foxMailCfg = foxMail.router;
  };

  # Anubis' data (bot rules, crawler IP lists) for the routers to block the same networks
  anubisSrc = nixpkgs.legacyPackages.x86_64-linux.anubis.src;

  # The monorepo's projects that build with more than their own toolchain, for CI and by
  # hand: `nix build ./nix#plsrdp`, `nix develop ./nix#netcmdr`. Same derivations as the
  # hosts get (nix/packages), on plain nixpkgs.
  packages.x86_64-linux = projectPackages;
  devShells.x86_64-linux = nixpkgs.lib.mapAttrs (name: pkg: pkg.devShell) (
    nixpkgs.lib.filterAttrs (name: pkg: pkg ? devShell) projectPackages
  );

  foxDenLib = foxDenLib;
  self = self;
}
