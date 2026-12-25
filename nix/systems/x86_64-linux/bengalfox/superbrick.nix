{ config, ... }:
let
  mkVlanHost = config.lib.foxDenSys.mkVlanHost;

  # Their ports are forwarded from one address, so each needs its own
  forward = server: {
    protocol = "udp";
    port = config.foxDen.services.superbrick-server.${server}.port;
  };
in
{
  # SuperBrick worlds for those with an account at bricks.doridian.net. The
  # hub there (icefox) lists these as its `ownServers` has them
  foxDen.services.superbrick-server = {
    bricks1 = {
      enable = true;
      host = "bricks1";
      # Its world is from before there were several
      unit = "superbrick-server";
      serverName = "Bricks 1";
      description = "The first world";
      rules = {
        mode = "survival";
        breaking = true;
        crashes = "nothing";
        storms = "push";
        death = "keep";
        fighting = false;
        # Everyone may fly about unseen and look
        spectating = true;
      };
    };

    # Anarchy: everything that can break or hurt does
    redzone = {
      enable = true;
      host = "redzone";
      serverName = "Redzone";
      description = "Anarchy: everything breaks, and everyone's out for themselves";
      port = 4434;
      seed = 2;
      rules = {
        mode = "survival";
        breaking = true;
        crashes = "everything";
        storms = "damage";
        death = "drop";
        fighting = true;
        hostiles = true;
        ravages = "everything";
        # Harder the further out one goes
        danger = true;
        # Only ops may
        spectating = false;
        # Hours until loose bits nobody has touched are gone
        debris = 24;
      };
    };
  };

  foxDen.hosts.hosts = {
    bricks1 = mkVlanHost 2 {
      dns = {
        fqdns = [ "bricks1.doridian.net" ];
        dynDns = true;
      };
      firewall.portForwards = [ (forward "bricks1") ];
      addresses = [
        "10.2.11.49/16"
        "fd2c:f4cb:63be:2::b31/64"
      ];
    };
    redzone = mkVlanHost 2 {
      dns = {
        fqdns = [ "redzone.doridian.net" ];
        dynDns = true;
      };
      firewall.portForwards = [ (forward "redzone") ];
      addresses = [
        "10.2.11.50/16"
        "fd2c:f4cb:63be:2::b32/64"
      ];
    };
  };
}
