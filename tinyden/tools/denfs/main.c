// denfs: Linux tool for tinyden's mirrored USB sticks.
#include <errno.h>
#include <getopt.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <time.h>

#include "denfs.h"
#include "posixdev.h"
#ifdef DENFS_HAVE_FUSE
#include "fusefront.h"
#endif

static void usage(void) {
    fprintf(stderr,
            "usage: denfs <command> [options] ...\n"
            "\n"
            "  mkfs [-b BLOCKSIZE] [-L LABEL] DEV...      format DEVs as one mirror\n"
            "  status DEV...                              members, generation, space, health\n"
            "  fsck DEV...                                check the tree (read-only)\n"
            "  scrub [-n] DEV...                          check every copy, repair bad ones (-n: don't repair)\n"
            "  replace SLOT NEWDEV DEV...                 make NEWDEV member SLOT and resilver it\n"
            "  mount [-r] [-f] DEV... MOUNTPOINT          mount with FUSE (-r read-only, -f foreground)\n"
            "  ls [-r] PATH DEV...                        list a directory\n"
            "  get PATH OUTFILE DEV...                    copy a file out\n"
            "  put INFILE PATH DEV...                     copy a file in\n"
            "\n"
            "Options for every command that mounts:\n"
            "  -D   allow writing with a member missing (degraded)\n"
            "  -v   verbose\n");
    exit(2);
}

static denfs_dev devs[DENFS_MAX_DEVS];
static int ndevs;

static void open_devs(int argc, char **argv, bool ro) {
    if (argc < 1) usage();
    if (argc > DENFS_MAX_DEVS) {
        fprintf(stderr, "at most %d devices\n", DENFS_MAX_DEVS);
        exit(2);
    }
    for (int i = 0; i < argc; i++) {
        int r = posixdev_open(argv[i], ro, &devs[ndevs]);
        if (r) {
            fprintf(stderr, "%s: %s\n", argv[i], strerror(-r));
            exit(1);
        }
        ndevs++;
    }
}

static void close_devs(void) {
    for (int i = 0; i < ndevs; i++) posixdev_close(&devs[i]);
    ndevs = 0;
}

static bool opt_degraded;

static denfs *do_mount(bool ro) {
    denfs_mount_opts o = {.readonly = ro, .allow_degraded = opt_degraded, .cache_nodes = 4096, .wcache_chunks = 16};
    denfs *fs;
    int r = denfs_mount(devs, ndevs, &posix_env, &o, &fs);
    if (r) {
        fprintf(stderr, "mount failed: %s\n", strerror(-r));
        exit(1);
    }
    return fs;
}

static void fin(denfs *fs) {
    int r = denfs_unmount(fs);
    close_devs();
    if (r) {
        fprintf(stderr, "unmount failed: %s\n", strerror(-r));
        exit(1);
    }
}

static const char *state_name(int s) {
    switch (s) {
    case DENFS_DEV_ACTIVE: return "in sync";
    case DENFS_DEV_MISSING: return "missing";
    case DENFS_DEV_RESILVER: return "resilvering";
    default: return "empty";
    }
}

static void print_uuid(const uint8_t *u) {
    for (int i = 0; i < 16; i++) printf("%02x%s", u[i], (i == 3 || i == 5 || i == 7 || i == 9) ? "-" : "");
}

static void print_status(denfs *fs) {
    denfs_status st;
    denfs_get_status(fs, &st);
    printf("filesystem ");
    print_uuid(st.fs_uuid);
    printf("  label \"%s\"\n", st.label);
    printf("generation %llu, block size %u\n", (unsigned long long)st.gen, st.block_size);
    double gib = 1024.0 * 1024 * 1024;
    printf("space      %.2f GiB of %.2f GiB free\n", (double)st.free_blocks * st.block_size / gib,
           (double)st.total_blocks * st.block_size / gib);
    printf("health     %s%s%s\n", st.failed ? "FAILED" : st.degraded ? "DEGRADED" : "ok",
           st.readonly ? " (read-only)" : "", st.unrecoverable ? ", UNRECOVERABLE ERRORS" : "");
    for (int i = 0; i < st.ndevs; i++) {
        denfs_dev_status *d = &st.devs[i];
        if (d->state == DENFS_DEV_EMPTY) continue;
        printf("member %d   %-12s %-12s ", i, d->present ? d->name : "-",
               d->diverged ? "DIVERGED" : state_name(d->state));
        print_uuid(d->uuid);
        printf("  read err %llu, csum err %llu, write err %llu, repaired %llu\n", (unsigned long long)d->read_errors,
               (unsigned long long)d->csum_errors, (unsigned long long)d->write_errors,
               (unsigned long long)d->repaired);
    }
}

static int cmd_mkfs(int argc, char **argv) {
    denfs_mkfs_opts o = {0};
    int c;
    while ((c = getopt(argc, argv, "b:L:")) != -1) {
        if (c == 'b')
            o.block_size = (uint32_t)strtoul(optarg, NULL, 0);
        else if (c == 'L')
            o.label = optarg;
        else
            usage();
    }
    open_devs(argc - optind, argv + optind, false);
    int r = denfs_mkfs(devs, ndevs, &posix_env, &o);
    if (r) {
        fprintf(stderr, "mkfs failed: %s\n", strerror(-r));
        return 1;
    }
    denfs *fs = do_mount(true);
    print_status(fs);
    fin(fs);
    return 0;
}

static int common_opts(int argc, char **argv, const char *extra, int *flags) {
    int c;
    char spec[32];
    snprintf(spec, sizeof(spec), "Dv%s", extra);
    while ((c = getopt(argc, argv, spec)) != -1) {
        if (c == 'D')
            opt_degraded = true;
        else if (c == 'v')
            posix_log_level = DENFS_LOG_DEBUG;
        else if (c == '?')
            usage();
        else
            *flags |= 1 << (c - 'a');
    }
    return optind;
}

#define FLAG(f, ch) ((f) & (1 << ((ch) - 'a')))

static int cmd_status(int argc, char **argv) {
    int f = 0, i = common_opts(argc, argv, "", &f);
    open_devs(argc - i, argv + i, true);
    denfs *fs = do_mount(true);
    print_status(fs);
    fin(fs);
    return 0;
}

static int cmd_fsck(int argc, char **argv) {
    int f = 0, i = common_opts(argc, argv, "", &f);
    open_devs(argc - i, argv + i, true);
    denfs *fs = do_mount(true);
    long p = denfs_fsck(fs);
    fin(fs);
    if (p < 0) {
        fprintf(stderr, "fsck failed: %s\n", strerror((int)-p));
        return 1;
    }
    printf("%ld problems\n", p);
    return p ? 1 : 0;
}

static int cmd_scrub(int argc, char **argv) {
    int f = 0, i = common_opts(argc, argv, "n", &f);
    bool ro = FLAG(f, 'n');
    open_devs(argc - i, argv + i, ro);
    denfs *fs = do_mount(ro);
    int r = denfs_scrub_running(fs) ? 0 : denfs_scrub_start(fs);
    time_t last = 0;
    while (r == 0) {
        r = denfs_scrub_step(fs, 256);
        denfs_status st;
        denfs_get_status(fs, &st);
        if (time(NULL) != last || r) {
            last = time(NULL);
            fprintf(stderr, "\r%llu items, %llu MiB checked, %llu repaired, %llu unrecoverable   ",
                    (unsigned long long)st.scrub_items, (unsigned long long)(st.scrub_bytes >> 20),
                    (unsigned long long)st.scrub_repaired, (unsigned long long)st.scrub_unrecoverable);
        }
    }
    fprintf(stderr, "\n");
    denfs_status st;
    denfs_get_status(fs, &st);
    fin(fs);
    if (r < 0) {
        fprintf(stderr, "scrub failed: %s\n", strerror(-r));
        return 1;
    }
    return st.last_scrub_unrecoverable ? 1 : 0;
}

static int cmd_replace(int argc, char **argv) {
    int f = 0, i = common_opts(argc, argv, "", &f);
    if (argc - i < 3) usage();
    int slot = atoi(argv[i]);
    denfs_dev nd;
    int r = posixdev_open(argv[i + 1], false, &nd);
    if (r) {
        fprintf(stderr, "%s: %s\n", argv[i + 1], strerror(-r));
        return 1;
    }
    opt_degraded = true;
    open_devs(argc - i - 2, argv + i + 2, false);
    denfs *fs = do_mount(false);
    r = denfs_replace(fs, slot, &nd);
    if (r) {
        fprintf(stderr, "replace failed: %s\n", strerror(-r));
        fin(fs);
        return 1;
    }
    while ((r = denfs_scrub_step(fs, 256)) == 0) {
    }
    print_status(fs);
    fin(fs);
    posixdev_close(&nd);
    return r < 0;
}

#ifdef DENFS_HAVE_FUSE
static int cmd_mount(int argc, char **argv) {
    int f = 0, i = common_opts(argc, argv, "rf", &f);
    if (argc - i < 2) usage();
    bool ro = FLAG(f, 'r');
    open_devs(argc - i - 1, argv + i, ro);
    denfs *fs = do_mount(ro);
    denfs_status st;
    denfs_get_status(fs, &st);
    if (st.degraded) fprintf(stderr, "warning: mirror is degraded; see `denfs status`\n");
    return fuse_front_main(fs, argv[argc - 1], FLAG(f, 'f'), st.readonly);
}
#endif

static int ls_cb(void *ctx, const char *name, uint64_t ino, uint32_t mode, uint64_t next) {
    denfs *fs = ctx;
    denfs_stat st;
    if (denfs_getattr(fs, ino, &st) == 0) {
        char t[32];
        time_t mt = (time_t)st.mtime;
        strftime(t, sizeof(t), "%Y-%m-%d %H:%M", localtime(&mt));
        printf("%c%04o %12llu %s %s%s\n", S_ISDIR(st.mode) ? 'd' : S_ISLNK(st.mode) ? 'l' : '-', st.mode & 07777,
               (unsigned long long)st.size, t, name, S_ISDIR(st.mode) ? "/" : "");
    }
    return 0;
}

static int cmd_ls(int argc, char **argv) {
    int f = 0, i = common_opts(argc, argv, "", &f);
    if (argc - i < 2) usage();
    open_devs(argc - i - 1, argv + i + 1, true);
    denfs *fs = do_mount(true);
    uint64_t ino;
    int r = denfs_resolve(fs, argv[i], &ino);
    if (!r) r = denfs_readdir(fs, ino, 0, ls_cb, fs);
    fin(fs);
    if (r) fprintf(stderr, "%s: %s\n", argv[i], strerror(-r));
    return r ? 1 : 0;
}

static int cmd_get(int argc, char **argv) {
    int f = 0, i = common_opts(argc, argv, "", &f);
    if (argc - i < 3) usage();
    open_devs(argc - i - 2, argv + i + 2, true);
    denfs *fs = do_mount(true);
    uint64_t ino;
    int r = denfs_resolve(fs, argv[i], &ino);
    FILE *out = r ? NULL : fopen(argv[i + 1], "wb");
    if (!r && !out) r = -errno;
    static char buf[1 << 20];
    for (uint64_t off = 0; !r;) {
        long n = denfs_read(fs, ino, off, buf, sizeof(buf));
        if (n < 0) r = (int)n;
        if (n <= 0) break;
        if (fwrite(buf, 1, (size_t)n, out) != (size_t)n) r = -EIO;
        off += (uint64_t)n;
    }
    if (out && fclose(out)) r = r ? r : -errno;
    fin(fs);
    if (r) fprintf(stderr, "get: %s\n", strerror(-r));
    return r ? 1 : 0;
}

static int cmd_put(int argc, char **argv) {
    int f = 0, i = common_opts(argc, argv, "", &f);
    if (argc - i < 3) usage();
    FILE *in = fopen(argv[i], "rb");
    if (!in) {
        perror(argv[i]);
        return 1;
    }
    open_devs(argc - i - 2, argv + i + 2, false);
    denfs *fs = do_mount(false);
    const char *path = argv[i + 1];
    const char *slash = strrchr(path, '/');
    char dir[4096];
    snprintf(dir, sizeof(dir), "%.*s", slash ? (int)(slash - path) : 0, path);
    uint64_t dino, ino;
    int r = denfs_resolve(fs, dir[0] ? dir : "/", &dino);
    const char *name = slash ? slash + 1 : path;
    if (!r) {
        r = denfs_lookup(fs, dino, name, &ino);
        if (r == -ENOENT) r = denfs_create(fs, dino, name, 0644, &ino);
        else if (!r) r = denfs_setattr(fs, ino, DENFS_SET_SIZE, &(denfs_stat){.size = 0});
    }
    static char buf[1 << 20];
    for (uint64_t off = 0; !r;) {
        size_t n = fread(buf, 1, sizeof(buf), in);
        if (n == 0) break;
        long w = denfs_write(fs, ino, off, buf, n);
        if (w < 0) r = (int)w;
        off += n;
    }
    fclose(in);
    fin(fs);
    if (r) fprintf(stderr, "put: %s\n", strerror(-r));
    return r ? 1 : 0;
}

int main(int argc, char **argv) {
    if (argc < 2) usage();
    const char *cmd = argv[1];
    argc--;
    argv++;
    if (!strcmp(cmd, "mkfs")) return cmd_mkfs(argc, argv);
    if (!strcmp(cmd, "status")) return cmd_status(argc, argv);
    if (!strcmp(cmd, "fsck")) return cmd_fsck(argc, argv);
    if (!strcmp(cmd, "scrub")) return cmd_scrub(argc, argv);
    if (!strcmp(cmd, "replace")) return cmd_replace(argc, argv);
#ifdef DENFS_HAVE_FUSE
    if (!strcmp(cmd, "mount")) return cmd_mount(argc, argv);
#endif
    if (!strcmp(cmd, "ls")) return cmd_ls(argc, argv);
    if (!strcmp(cmd, "get")) return cmd_get(argc, argv);
    if (!strcmp(cmd, "put")) return cmd_put(argc, argv);
    usage();
}
