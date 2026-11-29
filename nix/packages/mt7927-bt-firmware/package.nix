# Bluetooth firmware for the MediaTek MT7927 (BT side: MT6639 over USB). The kernel
# has the driver and device IDs, and linux-firmware has the wifi half, but not this
# blob. It comes from ASUS's Windows driver (mtkwlan.dat), like mediatek-mt7927-dkms.
{ pkgs, ... }:
let
  driver = "DRV_WiFi_MTK_MT7925_MT7927_TP_W11_64_V5603998_20250709R.zip";
  blob = "BT_RAM_CODE_MT6639_2_1_hdr.bin";
in
pkgs.stdenvNoCC.mkDerivation {
  pname = "mt7927-bt-firmware";
  version = "5603998";

  # Fixed-output: ASUS only hands out short-lived signed URLs, so fetch through
  # their token API here and keep just the blob (the zip is 23M)
  outputHashMode = "recursive";
  outputHashAlgo = "sha256";
  outputHash = "sha256-d72lKr0itVkkBFoNOVwoYpRuQNXeFoa/vEMpT4wWTWo=";

  nativeBuildInputs = with pkgs; [
    cacert
    curl
    jq
    python3
  ];

  dontUnpack = true;

  buildPhase = ''
    runHook preBuild

    file='https://dlcdnta.asus.com/pub/ASUS/mb/08WIRELESS/${driver}?model=ROG%20CROSSHAIR%20X870E%20HERO'
    token=$(curl -sSf -X POST -H 'Origin: https://rog.asus.com' \
      --get --data-urlencode "filePath=$file" --data-urlencode systemCode=rog \
      https://cdnta.asus.com/api/v1/TokenHQ)
    curl -sSfL -o driver.zip "$file$(jq -r \
      '.result | "&Signature=\(.signature)&Expires=\(.expires)&Key-Pair-Id=\(.keyPairId)"' \
      <<<"$token")"

    python3 ${./extract.py} driver.zip ${blob} ${blob}

    runHook postBuild
  '';

  installPhase = ''
    runHook preInstall
    install -Dm444 ${blob} $out/lib/firmware/mediatek/mt7927/${blob}
    runHook postInstall
  '';
}
