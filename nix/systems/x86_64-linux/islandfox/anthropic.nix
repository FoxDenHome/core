{ config, ... }:
{
  sops.secrets."anthropic-oauth-secret" = config.lib.foxDen.sops.mkIfAvailable {
    mode = "0400";
    owner = "kanidm";
    group = "kanidm";
  };
  foxDen.dns.records = [
    {
      fqdn = "foxden.network";
      type = "TXT";
      ttl = 3600;
      value = "anthropic-domain-verification-6kmvr0=LAbewwKo7TUTgHkmwEu5HSvOT";
      horizon = "*";
    }
  ];
  services.kanidm.provision.systems.oauth2.anthropic = config.lib.foxDen.sops.mkIfAvailable {
    present = true;
    public = false;
    displayName = "Anthropic (Claude)";
    imageFile = ../../../files/icons/claude.svg;
    basicSecretFile = config.sops.secrets."anthropic-oauth-secret".path;
    originUrl = "https://auth.workos.com/sso/oidc/DCfxCoVBEWVpWzYmzPI21m3zu/callback";
    originLanding = "https://claude.ai";
    scopeMaps.idm_all_persons = [
      "email"
      "groups"
      "openid"
      "profile"
    ];
  };
}
