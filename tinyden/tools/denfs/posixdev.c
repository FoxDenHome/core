#include "posixdev.h"

#include <errno.h>
#include <fcntl.h>
#include <linux/fs.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/ioctl.h>
#include <sys/random.h>
#include <sys/stat.h>
#include <time.h>
#include <unistd.h>

typedef struct pdev {
    int fd;
} pdev;

static int p_read(void *ctx, uint64_t off, void *buf, size_t len) {
    pdev *d = ctx;
    uint8_t *p = buf;
    while (len) {
        ssize_t n = pread(d->fd, p, len, (off_t)off);
        if (n < 0) {
            if (errno == EINTR) continue;
            return -errno;
        }
        if (n == 0) {
            memset(p, 0, len); // past the end of a sparse image
            return 0;
        }
        p += n;
        off += (uint64_t)n;
        len -= (size_t)n;
    }
    return 0;
}

static int p_write(void *ctx, uint64_t off, const void *buf, size_t len) {
    pdev *d = ctx;
    const uint8_t *p = buf;
    while (len) {
        ssize_t n = pwrite(d->fd, p, len, (off_t)off);
        if (n < 0) {
            if (errno == EINTR) continue;
            return -errno;
        }
        p += n;
        off += (uint64_t)n;
        len -= (size_t)n;
    }
    return 0;
}

static int p_flush(void *ctx) {
    pdev *d = ctx;
    return fdatasync(d->fd) < 0 ? -errno : 0;
}

static const denfs_dev_ops p_ops = {.read = p_read, .write = p_write, .flush = p_flush};

int posixdev_open(const char *path, bool readonly, denfs_dev *out) {
    int fd = open(path, (readonly ? O_RDONLY : O_RDWR) | O_CLOEXEC);
    if (fd < 0) return -errno;
    struct stat st;
    if (fstat(fd, &st) < 0) {
        int e = -errno;
        close(fd);
        return e;
    }
    uint64_t size = (uint64_t)st.st_size;
    if (S_ISBLK(st.st_mode) && ioctl(fd, BLKGETSIZE64, &size) < 0) {
        int e = -errno;
        close(fd);
        return e;
    }
    pdev *d = malloc(sizeof(*d));
    if (!d) {
        close(fd);
        return -ENOMEM;
    }
    d->fd = fd;
    memset(out, 0, sizeof(*out));
    out->ops = &p_ops;
    out->ctx = d;
    out->size = size;
    const char *base = strrchr(path, '/');
    snprintf(out->name, sizeof(out->name), "%s", base ? base + 1 : path);
    return 0;
}

void posixdev_close(denfs_dev *dev) {
    pdev *d = dev->ctx;
    if (!d) return;
    close(d->fd);
    free(d);
    dev->ctx = NULL;
}

int posix_log_level = DENFS_LOG_INFO;

static int64_t p_now(void *ctx, uint32_t *nsec) {
    struct timespec ts;
    clock_gettime(CLOCK_REALTIME, &ts);
    if (nsec) *nsec = (uint32_t)ts.tv_nsec;
    return ts.tv_sec;
}

static void p_random(void *ctx, void *buf, size_t len) {
    uint8_t *p = buf;
    while (len) {
        ssize_t n = getrandom(p, len, 0);
        if (n <= 0) continue;
        p += n;
        len -= (size_t)n;
    }
}

static void p_log(void *ctx, int level, const char *msg) {
    static const char *names[] = {"error", "warning", "info", "debug"};
    if (level <= posix_log_level) fprintf(stderr, "denfs %s: %s\n", names[level], msg);
}

const denfs_env posix_env = {p_now, p_random, p_log, NULL};
