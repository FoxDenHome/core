// denfs-sftpd: the firmware's SFTP server, run on Linux against image files
// or sticks. For testing densftp with real SSH clients.
//
//   denfs-sftpd [-p PORT] [-k AUTHORIZED_KEYS] [-H HOSTKEY] [-S] DEV...
//
// Any username may log in with a key listed in AUTHORIZED_KEYS. Each user
// gets /<user> unless -S (shared root). HOSTKEY is created if missing.
#include <arpa/inet.h>
#include <errno.h>
#include <netinet/in.h>
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/socket.h>
#include <unistd.h>

#include "densftp.h"
#include "posixdev.h"

static denfs *FS;
static pthread_mutex_t L = PTHREAD_MUTEX_INITIALIZER;
static const char *keys_path = "authorized_keys";

static denfs *acquire(void *ctx, uint32_t *mount_id) {
    pthread_mutex_lock(&L);
    *mount_id = 1; // one mount for the life of the process
    return FS;
}
static void release(void *ctx) { pthread_mutex_unlock(&L); }

static bool authorize(void *ctx, const char *user, const char *type, const uint8_t *key, size_t len) {
    FILE *f = fopen(keys_path, "r");
    if (!f) return false;
    char line[4096];
    bool ok = false;
    while (!ok && fgets(line, sizeof(line), f))
        if (line[0] != '#') ok = densftp_key_matches(line, key, len);
    fclose(f);
    return ok;
}

static void slog(void *ctx, int level, const char *msg) {
    static const char *n[] = {"error", "warning", "info", "debug"};
    if (level <= posix_log_level) fprintf(stderr, "sftpd %s: %s\n", n[level], msg);
}

typedef struct conn {
    int fd;
    char peer[64];
} conn;

static void *serve(void *arg) {
    conn *c = arg;
    densftp_serve(c->fd, c->peer);
    close(c->fd);
    free(c);
    return NULL;
}

static void *committer(void *arg) {
    for (;;) {
        sleep(1);
        pthread_mutex_lock(&L);
        denfs_maybe_commit(FS, 5);
        pthread_mutex_unlock(&L);
    }
    return NULL;
}

static int load_host_key(const char *path, uint8_t *der, size_t *len) {
    FILE *f = fopen(path, "rb");
    if (f) {
        *len = fread(der, 1, 1024, f);
        fclose(f);
        return *len ? 0 : -EIO;
    }
    int r = densftp_make_host_key(der, 1024, len);
    if (r) return r;
    f = fopen(path, "wb");
    if (!f || fwrite(der, 1, *len, f) != *len) return -errno;
    fclose(f);
    fprintf(stderr, "created host key %s\n", path);
    return 0;
}

int main(int argc, char **argv) {
    int port = 2222, c;
    const char *hostkey = "sftpd_host_key.der";
    bool shared = false;
    while ((c = getopt(argc, argv, "p:k:H:Sv")) != -1) {
        switch (c) {
        case 'p': port = atoi(optarg); break;
        case 'k': keys_path = optarg; break;
        case 'H': hostkey = optarg; break;
        case 'S': shared = true; break;
        case 'v': posix_log_level = DENFS_LOG_DEBUG; break;
        default:
            fprintf(stderr, "usage: denfs-sftpd [-p PORT] [-k AUTHORIZED_KEYS] [-H HOSTKEY] [-S] DEV...\n");
            return 2;
        }
    }
    if (optind >= argc) return 2;
    denfs_dev devs[DENFS_MAX_DEVS];
    int n = 0;
    for (int i = optind; i < argc && n < DENFS_MAX_DEVS; i++) {
        int r = posixdev_open(argv[i], false, &devs[n]);
        if (r) {
            fprintf(stderr, "%s: %s\n", argv[i], strerror(-r));
            return 1;
        }
        n++;
    }
    int r = denfs_mount(devs, n, &posix_env, &(denfs_mount_opts){.cache_nodes = 4096}, &FS);
    if (r) {
        fprintf(stderr, "mount: %s\n", strerror(-r));
        return 1;
    }
    uint8_t der[1024];
    size_t derlen;
    densftp_ops ops = {.acquire = acquire, .release = release, .authorize = authorize, .log = slog};
    densftp_config cfg = {.home_dirs = !shared, .commit_on_close = true, .idle_timeout_s = 600};
    if ((r = load_host_key(hostkey, der, &derlen))) {
        fprintf(stderr, "host key %s: %s\n", hostkey, strerror(-r));
        return 1;
    }
    cfg.host_key = der;
    cfg.host_key_len = derlen;
    if ((r = densftp_init(&cfg, &ops))) {
        fprintf(stderr, "densftp_init: %d\n", r);
        return 1;
    }
    char fp[64];
    if (densftp_host_key_fingerprint(der, derlen, fp, sizeof(fp)) == 0) fprintf(stderr, "host key %s\n", fp);

    // Loopback only: this is a test server
    int ls = socket(AF_INET, SOCK_STREAM, 0);
    int one = 1;
    setsockopt(ls, SOL_SOCKET, SO_REUSEADDR, &one, sizeof(one));
    struct sockaddr_in a = {.sin_family = AF_INET, .sin_port = htons((uint16_t)port),
                            .sin_addr.s_addr = htonl(INADDR_LOOPBACK)};
    if (bind(ls, (struct sockaddr *)&a, sizeof(a)) < 0 || listen(ls, 8) < 0) {
        perror("listen");
        return 1;
    }
    fprintf(stderr, "listening on 127.0.0.1:%d\n", port);
    pthread_t t;
    pthread_create(&t, NULL, committer, NULL);
    for (;;) {
        struct sockaddr_in peer;
        socklen_t pl = sizeof(peer);
        int fd = accept(ls, (struct sockaddr *)&peer, &pl);
        if (fd < 0) continue;
        conn *cn = malloc(sizeof(*cn));
        cn->fd = fd;
        inet_ntop(AF_INET, &peer.sin_addr, cn->peer, sizeof(cn->peer));
        pthread_create(&t, NULL, serve, cn);
        pthread_detach(t);
    }
}
