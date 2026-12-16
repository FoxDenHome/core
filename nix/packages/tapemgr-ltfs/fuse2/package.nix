# libfuse 2, which nixpkgs dropped as EOL. LTFS has no FUSE 3 support yet.
# Trimmed down from nixpkgs' pkgs/os-specific/linux/fuse/common.nix.
{
  lib,
  stdenv,
  fetchFromGitHub,
  fetchpatch,
  util-linux,
  gettext,
  shadow,
  autoreconfHook,
  runtimeShell,
}:
stdenv.mkDerivation rec {
  pname = "fuse";
  version = "2.9.9";

  src = fetchFromGitHub {
    owner = "libfuse";
    repo = "libfuse";
    tag = "fuse-${version}";
    hash = "sha256-dgjM6M7xk5MHi9xPyCyvF0vq0KM8UCsEYBcMhkrdvfs=";
  };

  strictDeps = true;

  patches =
    lib.optional (stdenv.hostPlatform.isAarch64 || stdenv.hostPlatform.isLoongArch64) (fetchpatch {
      url = "https://github.com/libfuse/libfuse/commit/914871b20a901e3e1e981c92bc42b1c93b7ab81b.patch";
      hash = "sha256-6hqu5npSUN8I7XLZRiCl+b60Sweb1n2ZZz5LroIzkvA=";
    })
    ++ [
      ./fuse2-Do-not-set-FUSERMOUNT_DIR.patch
      (fetchpatch {
        url = "https://gitweb.gentoo.org/repo/gentoo.git/plain/sys-fs/fuse/files/fuse-2.9.9-closefrom-glibc-2-34.patch?id=8a970396fca7aca2d5a761b8e7a8242f1eef14c9";
        hash = "sha256-ELYBW/wxRcSMssv7ejCObrpsJHtOPJcGq33B9yHQII4=";
      })
      ./fuse2-gettext-0.25.patch
    ];

  nativeBuildInputs = [
    autoreconfHook
    gettext
  ];

  outputs = [
    "bin"
    "out"
    "dev"
    "man"
  ];

  # Call the setuid wrapper, not $out/bin/fusermount
  env.NIX_CFLAGS_COMPILE = ''-DFUSERMOUNT_DIR="/run/wrappers/bin"'';

  preConfigure = ''
    substituteInPlace lib/mount_util.c \
      --replace-fail "/bin/mount" "${lib.getBin util-linux}/bin/mount" \
      --replace-fail "/bin/umount" "${lib.getBin util-linux}/bin/umount"
    substituteInPlace util/mount.fuse.c \
      --replace-fail "/bin/sh" "${runtimeShell}" \
      --replace-fail '"su"' '"${lib.getBin shadow.su}/bin/su"'

    export MOUNT_FUSE_PATH=$bin/bin
    export INIT_D_PATH=$TMPDIR/etc/init.d
    export UDEV_RULES_PATH=$TMPDIR/etc/udev/rules.d
  '';

  doCheck = false;

  # Don't pull the fusermount binary into dependents
  propagatedBuildOutputs = [ "out" ];

  meta = {
    description = "Library that allows filesystems to be implemented in user space";
    homepage = "https://github.com/libfuse/libfuse";
    platforms = lib.platforms.linux;
    license = with lib.licenses; [
      gpl2Only
      lgpl21Only
    ];
  };
}
