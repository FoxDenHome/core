# Fans held by PID loops. What the zones and numbers mean, and how they were tuned: pidfan/README.md.
{ lib, ... }:
{
  foxDen.services.pidfan = {
    enable = true;
    settings = lib.importJSON ../../../../pidfan/configs/capefox.json;
  };
}
