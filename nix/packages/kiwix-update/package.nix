{
  pkgs,
  ...
}:
pkgs.writers.writePython3Bin "kiwix-update" {
  # Formatting is ruff's (as lint.yml checks), not flake8's
  doCheck = false;
} (builtins.readFile ./kiwix-update.py)
