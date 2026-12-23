{
  foxDenLib,
  pkgs,
  lib,
  config,
  ...
}:
let
  services = foxDenLib.services;

  svcConfig = config.foxDen.services.superbrick-master;
  proto = if svcConfig.tls.enable then "https" else "http";
  listen = "127.0.0.1:8080";

  args = lib.escapeShellArgs (
    [
      # Passkeys are tied to this host name: changing it locks everyone out
      "--origin"
      "${proto}://${services.getFirstFQDN config svcConfig}"
      "--listen"
      listen
      "--data"
      "/var/lib/superbrick-master"
      "--game"
      "${pkgs.superbrick-web}"
      "--behind-proxy"
    ]
    ++ lib.optional (!svcConfig.registration) "--no-registration"
  );

  inviteCli = pkgs.writeShellScriptBin "superbrick-invite" ''
    exec ${lib.getExe pkgs.superbrick-master} ${args} --invite
  '';
in
{
  options.foxDen.services.superbrick-master = {
    registration = lib.mkEnableOption "making an account without an invite (superbrick-invite prints one)";
  }
  // services.http.mkOptions {
    name = "SuperBrick's master server, and the game in the browser";
  };

  config = lib.mkIf svcConfig.enable (
    lib.mkMerge [
      (services.http.make {
        inherit svcConfig pkgs config;
        name = "http-superbrick-master";
        target = "proxy_pass http://${listen};";
      }).config
      (services.make {
        inherit svcConfig pkgs config;
        name = "superbrick-master";
      }).config
      {
        environment.systemPackages = [ inviteCli ];

        systemd.services.superbrick-master = {
          confinement.packages = [ pkgs.superbrick-web ];

          serviceConfig = {
            ExecStart = "${lib.getExe pkgs.superbrick-master} ${args}";
            DynamicUser = true;
            StateDirectory = "superbrick-master";
            StateDirectoryMode = "0700";
            Type = "simple";
            Restart = "always";
          };

          wantedBy = [ "multi-user.target" ];
        };
      }
    ]
  );
}
