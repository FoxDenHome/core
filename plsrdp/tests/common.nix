# Base configuration for the machine under test.
{
  config,
  lib,
  pkgs,
  ...
}:
{
  services.desktopManager.plasma6.enable = true;

  services.plsrdp = {
    enable = true;
    port = 443;
    openFirewall = true;
  };

  users.users.alice = {
    isNormalUser = true;
    password = "alicepw";
    extraGroups = [
      "tss"
      "render"
    ];
  };
  users.users.bob = {
    isNormalUser = true;
    password = "bobpw";
  };

  # A user unit that must come up in alice's remote session (proves user@.service runs).
  security.tpm2.enable = true;
  # ssh-tpm-agent exits if its key directory is missing (fresh home).
  systemd.tmpfiles.rules = [ "d /home/alice/.ssh 0700 alice users -" ];
  systemd.user.services.ssh-tpm-agent = {
    description = "SSH agent for TPM-sealed keys";
    wantedBy = [ "default.target" ];
    unitConfig.ConditionUser = "alice";
    serviceConfig.ExecStart = "${pkgs.ssh-tpm-agent}/bin/ssh-tpm-agent";
  };

  environment.systemPackages = with pkgs; [
    config.services.plsrdp.package # plsrdp-testclient
    curl
    jq
    socat
    ssh-tpm-agent
    kdePackages.spectacle
  ];

  virtualisation = {
    memorySize = lib.mkDefault 4096;
    cores = 4;
    diskSize = 8192;
    tpm.enable = true;
  };
}
