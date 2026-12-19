/*
 * The USB sticks and the mirrored filesystem on them.
 *
 * The board's high-speed USB port feeds a 4-port hub; each stick that
 * enumerates as mass storage becomes a denfs device. One task (storage_task)
 * owns everything here: it installs and removes sticks, decides when to
 * mount, attaches sticks that come back, commits buffered writes and runs
 * scrubs. SFTP sessions use the filesystem between td_storage_lock() and
 * td_storage_unlock(); denfs itself is single-threaded.
 *
 * Mount policy:
 *   - Mount from every stick present, after they have settled. Sticks that
 *     are blank or belong to another filesystem are left alone.
 *   - If a member is missing, wait up to CONFIG_TD_MOUNT_WAIT_S after boot for
 *     it before mounting without it (read-only unless CONFIG_TD_ALLOW_DEGRADED).
 *   - A member that comes back while mounted read-write is attached and
 *     resilvered. If the mount is read-only because it was missing, remount.
 *   - A member that is pulled is detached; the last one unmounts.
 *
 * Throughput: the members of the mirror are written in parallel, one writer
 * task per stick. SFTP sessions hint at what they read and write
 * (td_storage_io_hint): this task then reads the next chunks ahead into
 * denfs's read cache, and writes completely written chunks to the sticks,
 * while the session is busy with crypto and the network. Both caches live in
 * PSRAM.
 *
 * No-sticks watchdog: the hub or the sticks can come up stuck, with nothing
 * enumerating. If no stick is present for CONFIG_TD_NO_STICKS_RESTART_S, the
 * device restarts. A restart doesn't power-cycle the hub or the sticks, so it
 * may not help: each restart in a row by the watchdog doubles the wait (up to
 * 64 times), and a stick turning up, or a power-on, starts over. It holds off
 * while usbrescue.c has found a wedged stick, which only a power cycle helps.
 * Before any restart, storage_shutdown() unmounts and stops USB.
 */
#include <string.h>
#include <sys/time.h>

#include "esp_attr.h"
#include "esp_heap_caps.h"
#include "esp_log.h"
#include "esp_system.h"
#include "esp_random.h"
#include "esp_timer.h"
#include "freertos/FreeRTOS.h"
#include "freertos/idf_additions.h"
#include "freertos/queue.h"
#include "freertos/semphr.h"
#include "freertos/task.h"
#include "sdkconfig.h"
#include "usb/msc_host.h"
#include "usb/usb_host.h"

#include "tinyden.h"

static const char *TAG = "storage";

#define MAX_STICKS DENFS_MAX_DEVS
#define SETTLE_US (3 * 1000000LL)  /* quiet time after a stick change before mounting */
/* Per SCSI command, and so the size of each stick's transfer buffer, which the
 * USB driver keeps in internal RAM: 32 KiB is as fast as 64 KiB, which took 64
 * KiB more of it per stick (16 KiB slows reads). */
#define MAX_IO (32 * 1024)
#define SCRUB_BUDGET 16
#ifdef CONFIG_TD_ALLOW_DEGRADED
#define ALLOW_DEGRADED true
#else
#define ALLOW_DEGRADED false
#endif            /* items (up to 64 KiB each) per lock hold */

typedef struct {
    bool used;
    bool gone;     /* unplugged: its I/O fails until denfs lets go of it */
    bool in_fs;    /* a present member of the mounted filesystem */
    bool rejected; /* attach refused; leave it alone until it is replugged */
    msc_host_device_handle_t msc;
    esp_blockdev_handle_t bdl;
    denfs_dev dev;
} stick_t;

typedef struct {
    enum { EV_CONNECTED, EV_DISCONNECTED, EV_READ_HINT, EV_WRITE_HINT, EV_SHUTDOWN } type;
    uint8_t address;
    msc_host_device_handle_t handle;
    /* hints */
    uint32_t mount_id;
    uint64_t ino, end;
} usb_event_t;

#define EVENT_QUEUE_LEN 32
#define RCACHE_CHUNKS 64  /* 4 MiB of PSRAM */
#define WCACHE_CHUNKS 64  /* 4 MiB of PSRAM */
#define WRITEBACK_BATCH 2 /* chunks per write hint */

/* One writer task per stick slot, so the mirror's members are written in
 * parallel (denfs_dev_ops write_start / write_wait). */
typedef struct {
    uint64_t off;
    const void *buf;
    size_t len;
} write_req_t;

typedef struct {
    QueueHandle_t req; /* write_req_t, one at a time */
    SemaphoreHandle_t done;
    int result;
} writer_t;

static stick_t s_sticks[MAX_STICKS];
static writer_t s_writers[MAX_STICKS];
/* One call at a time per stick (write_start to write_wait counting as one):
 * the write-back's device writes run without s_lock (denfs_wb_io). */
static SemaphoreHandle_t s_stick_io[MAX_STICKS];
static SemaphoreHandle_t s_lock;
static TaskHandle_t s_task;           /* the storage task */
static SemaphoreHandle_t s_shut_done; /* given by the storage task after EV_SHUTDOWN */
static QueueHandle_t s_events;
static denfs *s_fs;
static int64_t s_last_change_us;
static bool s_mount_failed; /* don't retry until the set of sticks changes */
static int64_t s_next_scrub;  /* wall clock */

#define WD_MAGIC 0x74644e53u /* "tdNS" */
#define WD_MAX_SHIFT 6
/* Kept through esp_restart(), garbage after power-on: valid with the magic */
static RTC_NOINIT_ATTR uint32_t s_wd_magic;
static RTC_NOINIT_ATTR uint32_t s_wd_restarts;
static int64_t s_no_sticks_since; /* boot counts as the start */

/* ---- denfs environment ---------------------------------------------------------- */

static int64_t env_now(void *ctx, uint32_t *ns)
{
    struct timeval tv;
    gettimeofday(&tv, NULL);
    if (ns) {
        *ns = (uint32_t)tv.tv_usec * 1000;
    }
    return tv.tv_sec;
}

static void env_random(void *ctx, void *buf, size_t len)
{
    esp_fill_random(buf, len);
}

static void env_log(void *ctx, int level, const char *msg)
{
    switch (level) {
    case DENFS_LOG_ERR: ESP_LOGE("denfs", "%s", msg); break;
    case DENFS_LOG_WARN: ESP_LOGW("denfs", "%s", msg); break;
    case DENFS_LOG_INFO: ESP_LOGI("denfs", "%s", msg); break;
    default: ESP_LOGD("denfs", "%s", msg); break;
    }
}

static const denfs_env s_env = {env_now, env_random, env_log, NULL};

/* ---- Block device adapter -------------------------------------------------------- */

static int stick_read(stick_t *s, uint64_t off, void *buf, size_t len)
{
    if (s->gone) {
        return -EIO;
    }
    for (size_t done = 0; done < len;) {
        size_t n = len - done < MAX_IO ? len - done : MAX_IO;
        if (s->bdl->ops->read(s->bdl, (uint8_t *)buf + done, n, off + done, n) != ESP_OK) {
            g_td.stick_io_errors++;
            return -EIO;
        }
        done += n;
    }
    return 0;
}

static int stick_write(stick_t *s, uint64_t off, const void *buf, size_t len)
{
    if (s->gone) {
        return -EIO;
    }
    for (size_t done = 0; done < len;) {
        size_t n = len - done < MAX_IO ? len - done : MAX_IO;
        if (s->bdl->ops->write(s->bdl, (const uint8_t *)buf + done, off + done, n) != ESP_OK) {
            g_td.stick_io_errors++;
            return -EIO;
        }
        done += n;
    }
    return 0;
}

/*
 * The MSC driver sends no SYNCHRONIZE CACHE, so this can't force a stick's
 * own cache out. USB sticks generally finish a write before reporting it
 * done; if one doesn't, a commit cut short by power loss falls back to an
 * older superblock, and the other member still has the data.
 */
static int stick_flush(stick_t *s)
{
    if (s->gone) {
        return -EIO;
    }
    return s->bdl->ops->sync(s->bdl) == ESP_OK ? 0 : -EIO;
}

static int dev_read(void *ctx, uint64_t off, void *buf, size_t len)
{
    stick_t *s = ctx;
    xSemaphoreTake(s_stick_io[s - s_sticks], portMAX_DELAY);
    int r = stick_read(s, off, buf, len);
    xSemaphoreGive(s_stick_io[s - s_sticks]);
    return r;
}

static int dev_write(void *ctx, uint64_t off, const void *buf, size_t len)
{
    stick_t *s = ctx;
    xSemaphoreTake(s_stick_io[s - s_sticks], portMAX_DELAY);
    int r = stick_write(s, off, buf, len);
    xSemaphoreGive(s_stick_io[s - s_sticks]);
    return r;
}

static int dev_flush(void *ctx)
{
    stick_t *s = ctx;
    xSemaphoreTake(s_stick_io[s - s_sticks], portMAX_DELAY);
    int r = stick_flush(s);
    xSemaphoreGive(s_stick_io[s - s_sticks]);
    return r;
}

static void writer_task(void *arg)
{
    int i = (int)(intptr_t)arg;
    writer_t *w = &s_writers[i];
    for (;;) {
        write_req_t r;
        xQueueReceive(w->req, &r, portMAX_DELAY);
        w->result = stick_write(&s_sticks[i], r.off, r.buf, r.len); /* the caller holds s_stick_io */
        xSemaphoreGive(w->done);
    }
}

static int dev_write_start(void *ctx, uint64_t off, const void *buf, size_t len)
{
    stick_t *s = ctx;
    const write_req_t r = {off, buf, len};
    xSemaphoreTake(s_stick_io[s - s_sticks], portMAX_DELAY); /* until dev_write_wait */
    xQueueSend(s_writers[s - s_sticks].req, &r, portMAX_DELAY);
    return 0;
}

static int dev_write_wait(void *ctx)
{
    stick_t *s = ctx;
    writer_t *w = &s_writers[s - s_sticks];
    xSemaphoreTake(w->done, portMAX_DELAY);
    xSemaphoreGive(s_stick_io[s - s_sticks]);
    return w->result;
}

static const denfs_dev_ops s_dev_ops = {
    .read = dev_read,
    .write = dev_write,
    .flush = dev_flush,
    .write_start = dev_write_start,
    .write_wait = dev_write_wait,
};

/* ---- USB ------------------------------------------------------------------------- */

static void usb_host_task(void *arg)
{
    for (;;) {
        uint32_t flags;
        usb_host_lib_handle_events(portMAX_DELAY, &flags);
    }
}

static void msc_event_cb(const msc_host_event_t *event, void *arg)
{
    usb_event_t ev = {0};
    if (event->event == MSC_DEVICE_CONNECTED) {
        ev.type = EV_CONNECTED;
        ev.address = event->device.address;
    } else if (event->event == MSC_DEVICE_DISCONNECTED) {
        ev.type = EV_DISCONNECTED;
        ev.handle = event->device.handle;
    } else {
        return;
    }
    xQueueSend(s_events, &ev, portMAX_DELAY);
}

static void wchar_to_ascii(const wchar_t *in, char *out, size_t cap)
{
    size_t o = 0;
    for (size_t i = 0; in[i] && o + 1 < cap; i++) {
        wchar_t c = in[i];
        out[o++] = (c > 32 && c < 127 && c != '/') ? (char)c : '_';
    }
    out[o] = '\0';
}

static void on_connected(uint8_t address)
{
    stick_t *s = NULL;
    for (int i = 0; i < MAX_STICKS; i++) {
        if (!s_sticks[i].used) {
            s = &s_sticks[i];
            break;
        }
    }
    if (!s) {
        ESP_LOGW(TAG, "USB device %u: already using %d sticks, ignoring it", address, MAX_STICKS);
        return;
    }
    msc_host_device_handle_t h;
    if (msc_host_install_device(address, &h) != ESP_OK) {
        ESP_LOGE(TAG, "USB device %u: MSC install failed", address);
        return;
    }
    msc_host_device_info_t info;
    esp_blockdev_handle_t bdl;
    if (msc_host_get_device_info(h, &info) != ESP_OK || msc_host_get_blockdev(h, &bdl) != ESP_OK) {
        ESP_LOGE(TAG, "USB device %u: no block device", address);
        msc_host_uninstall_device(h);
        return;
    }
    /*
     * The MSC driver keeps one transfer buffer per stick and, when a command
     * needs more, frees it and allocates a bigger one. If that allocation
     * fails it keeps the freed pointer, and the next command frees it again
     * (a heap double free that panics). So grow it to the largest command we
     * send (MAX_IO) now, at attach, while there is memory to spare, and it
     * never needs to grow later.
     */
    uint8_t *probe = heap_caps_malloc(MAX_IO, MALLOC_CAP_SPIRAM);
    if (!probe || bdl->ops->read(bdl, probe, MAX_IO, 0, MAX_IO) != ESP_OK) {
        free(probe);
        ESP_LOGE(TAG, "USB device %u: first read failed (or no memory for its transfer buffer)", address);
        msc_host_release_blockdev(bdl);
        msc_host_uninstall_device(h);
        return;
    }
    free(probe);
    char serial[24];
    wchar_to_ascii(info.iSerialNumber, serial, sizeof(serial));
    xSemaphoreTake(s_lock, portMAX_DELAY);
    *s = (stick_t){.used = true, .msc = h, .bdl = bdl};
    s->dev.ops = &s_dev_ops;
    s->dev.ctx = s;
    s->dev.size = (uint64_t)info.sector_count * info.sector_size;
    snprintf(s->dev.name, sizeof(s->dev.name), "usb%u-%s", address, serial[0] ? serial : "noserial");
    s_last_change_us = esp_timer_get_time();
    s_mount_failed = false;
    g_td.sticks_attached++;
    xSemaphoreGive(s_lock);
    ESP_LOGI(TAG, "%s: %04x:%04x, %llu MB, %lu-byte sectors", s->dev.name, info.idVendor, info.idProduct,
             (unsigned long long)(s->dev.size / 1000000), (unsigned long)info.sector_size);
}

/* Slot of a present member by device name, or -1. Under the lock. */
static int member_slot(const char *name)
{
    static denfs_status st; /* big; only used under the lock */
    denfs_get_status(s_fs, &st);
    for (int i = 0; i < st.ndevs; i++) {
        if (st.devs[i].present && strcmp(st.devs[i].name, name) == 0) {
            return i;
        }
    }
    return -1;
}

static void unmount_locked(void)
{
    if (!s_fs) {
        return;
    }
    int r = denfs_unmount(s_fs);
    if (r) {
        ESP_LOGW(TAG, "unmount: %d", r);
    }
    s_fs = NULL;
    for (int i = 0; i < MAX_STICKS; i++) {
        s_sticks[i].in_fs = false;
        s_sticks[i].rejected = false;
    }
    ESP_LOGI(TAG, "unmounted");
}

static void on_disconnected(msc_host_device_handle_t h)
{
    stick_t *s = NULL;
    for (int i = 0; i < MAX_STICKS; i++) {
        if (s_sticks[i].used && s_sticks[i].msc == h) {
            s = &s_sticks[i];
        }
    }
    if (!s) {
        msc_host_uninstall_device(h);
        return;
    }
    ESP_LOGW(TAG, "%s unplugged", s->dev.name);
    xSemaphoreTake(s_lock, portMAX_DELAY);
    s->gone = true;
    if (s_fs && s->in_fs) {
        int slot = member_slot(s->dev.name);
        int r = slot >= 0 ? denfs_detach(s_fs, slot) : -ENOENT;
        if (r) {
            /* the last member, or a read-only mount */
            ESP_LOGW(TAG, "can't detach %s (%d); unmounting", s->dev.name, r);
            unmount_locked();
        }
    }
    s->used = false;
    s_last_change_us = esp_timer_get_time();
    s_mount_failed = false;
    g_td.sticks_attached--;
    xSemaphoreGive(s_lock);
    msc_host_release_blockdev(s->bdl);
    msc_host_uninstall_device(h);
}

/* ---- Mounting -------------------------------------------------------------------- */

static void try_mount_locked(void)
{
    denfs_dev devs[MAX_STICKS];
    stick_t *owner[MAX_STICKS];
    int n = 0;
    for (int i = 0; i < MAX_STICKS; i++) {
        if (s_sticks[i].used && !s_sticks[i].gone) {
            owner[n] = &s_sticks[i];
            devs[n++] = s_sticks[i].dev;
        }
    }
    if (n == 0 || esp_timer_get_time() - s_last_change_us < SETTLE_US || s_mount_failed) {
        return;
    }
    const denfs_mount_opts opts = {
        .allow_degraded = ALLOW_DEGRADED,
        .cache_nodes = 512,
        .wcache_chunks = WCACHE_CHUNKS,
        .rcache_chunks = RCACHE_CHUNKS,
    };
    denfs *fs;
    int r = denfs_mount(devs, n, &s_env, &opts, &fs);
    if (r) {
        ESP_LOGE(TAG, "no filesystem on the %d stick(s) present (%d); format them with the denfs tool", n, r);
        s_mount_failed = true;
        return;
    }
    static denfs_status st;
    denfs_get_status(fs, &st);
    bool waiting = esp_timer_get_time() < (int64_t)CONFIG_TD_MOUNT_WAIT_S * 1000000;
    if (st.degraded && waiting) {
        ESP_LOGI(TAG, "a mirror member is missing; waiting up to %ds after boot for it", CONFIG_TD_MOUNT_WAIT_S);
        denfs_unmount(fs);
        s_mount_failed = true; /* retried when a stick arrives, or below once the wait is over */
        return;
    }
    s_fs = fs;
    g_td.mounts++;
    for (int i = 0; i < n; i++) {
        owner[i]->in_fs = member_slot(owner[i]->dev.name) >= 0;
        if (!owner[i]->in_fs) {
            ESP_LOGW(TAG, "%s is not part of the filesystem; leaving it alone", owner[i]->dev.name);
        }
    }
    ESP_LOGI(TAG, "mounted \"%s\": %llu of %llu MB free%s%s", st.label,
             (unsigned long long)(st.free_blocks * st.block_size / 1000000),
             (unsigned long long)(st.total_blocks * st.block_size / 1000000), st.degraded ? ", degraded" : "",
             st.readonly ? ", read-only" : "");
    s_next_scrub = 0; /* scrub after every mount */
}

/* Sticks that turned up while mounted. */
static void attach_new_locked(void)
{
    static denfs_status st;
    denfs_get_status(s_fs, &st);
    for (int i = 0; i < MAX_STICKS; i++) {
        stick_t *s = &s_sticks[i];
        if (!s->used || s->gone || s->in_fs || s->rejected ||
            esp_timer_get_time() - s_last_change_us < SETTLE_US) {
            continue;
        }
        if (st.readonly && st.degraded) {
            /* Read-only because a member was missing: mount again with it. */
            ESP_LOGI(TAG, "%s arrived; remounting with it", s->dev.name);
            unmount_locked();
            return;
        }
        int r = denfs_attach(s_fs, &s->dev);
        if (r == 0) {
            s->in_fs = true;
            ESP_LOGI(TAG, "%s rejoined the mirror; resilvering", s->dev.name);
        } else {
            s->rejected = true;
            ESP_LOGW(TAG, "%s not attached (%d): %s", s->dev.name, r,
                     r == -ESTALE ? "it was written on its own while away (split brain)"
                                  : "not a member of this filesystem");
        }
    }
}

/* ---- Housekeeping ---------------------------------------------------------------- */

static void housekeeping_locked(bool *scrubbing)
{
    if (!s_fs) {
        if (s_mount_failed && esp_timer_get_time() >= (int64_t)CONFIG_TD_MOUNT_WAIT_S * 1000000) {
            /* The boot wait is over: mount degraded with what is there. */
            static bool once;
            if (!once) {
                once = true;
                s_mount_failed = false;
            }
        }
        try_mount_locked();
        *scrubbing = false;
        return;
    }
    attach_new_locked();
    if (!s_fs) {
        return;
    }
    denfs_maybe_commit(s_fs, CONFIG_TD_COMMIT_INTERVAL_S);

    *scrubbing = denfs_scrub_running(s_fs);
    if (*scrubbing) {
        int r = denfs_scrub_step(s_fs, SCRUB_BUDGET);
        if (r != 0) {
            static denfs_status st;
            denfs_get_status(s_fs, &st);
            ESP_LOGI(TAG, "scrub %s: %llu MB checked, %llu repaired, %llu unrecoverable",
                     r == 1 ? "done" : "stopped", (unsigned long long)(st.scrub_bytes / 1000000),
                     (unsigned long long)st.scrub_repaired, (unsigned long long)st.scrub_unrecoverable);
            *scrubbing = false;
            int64_t now = env_now(NULL, NULL);
            s_next_scrub = CONFIG_TD_SCRUB_INTERVAL_H ? now + CONFIG_TD_SCRUB_INTERVAL_H * 3600LL : INT64_MAX;
        }
        return;
    }
    /* Wait for the clock, so the interval means something */
    if (td_clock_synced() && env_now(NULL, NULL) >= s_next_scrub) {
        if (denfs_scrub_start(s_fs) == 0) {
            ESP_LOGI(TAG, "scrub started");
            *scrubbing = true;
        } else {
            s_next_scrub = INT64_MAX; /* read-only: nothing it could repair */
        }
    }
}

/* Restarts if no stick has been present for too long; see the top. */
static void no_sticks_watchdog(void)
{
#if CONFIG_TD_NO_STICKS_RESTART_S > 0
    int64_t now = esp_timer_get_time();
    if (g_td.sticks_attached > 0) {
        s_no_sticks_since = -1;
        s_wd_restarts = 0;
        return;
    }
    if (s_no_sticks_since < 0) {
        s_no_sticks_since = now;
    }
    uint32_t shift = s_wd_restarts < WD_MAX_SHIFT ? s_wd_restarts : WD_MAX_SHIFT;
    int64_t wait_s = (int64_t)CONFIG_TD_NO_STICKS_RESTART_S << shift;
    if (td_usb_ports_wedged() > 0) {
        /* Only a power cycle helps a wedged stick, and pings are off to ask
         * for one: a restart would answer them again for a while. */
        return;
    }
    if (now - s_no_sticks_since >= wait_s * 1000000) {
        s_wd_restarts++;
        ESP_LOGE(TAG, "no USB stick for %llds; restarting (%lu in a row)", (long long)wait_s,
                 (unsigned long)s_wd_restarts);
        esp_restart();
    }
#endif
}

/*
 * Unmounts the vault, lets go of the sticks and turns the root port off, so
 * the sticks aren't left configured, maybe mid-command, on a bus that goes
 * quiet while the chip boots. A stick sometimes comes up wedged after a
 * restart (see usbrescue.c); this is to make that rarer. In the storage task.
 */
static void shutdown_storage_task(void)
{
    if (xSemaphoreTake(s_lock, pdMS_TO_TICKS(5000)) == pdTRUE) {
        unmount_locked();
    } else {
        ESP_LOGW(TAG, "shutdown: storage busy, restarting anyway");
    }
    for (int i = 0; i < MAX_STICKS; i++) {
        stick_t *s = &s_sticks[i];
        if (s->used) {
            msc_host_release_blockdev(s->bdl);
            msc_host_uninstall_device(s->msc);
            s->used = false;
        }
    }
    usb_host_lib_set_root_port_power(false);
    vTaskDelay(pdMS_TO_TICKS(200));
    ESP_LOGI(TAG, "shutdown: USB stopped");
}

/*
 * Runs in esp_restart() (OTA, /restart, the watchdogs, the rollback timer),
 * on whatever task called it. Unmounting writes out the write cache, which
 * takes more stack than some of those have (the restart tasks have 2 KiB),
 * so the storage task does it.
 */
static void storage_shutdown(void)
{
    if (xTaskGetCurrentTaskHandle() == s_task) {
        shutdown_storage_task();
        return;
    }
    const usb_event_t ev = {.type = EV_SHUTDOWN};
    if (xQueueSendToFront(s_events, &ev, pdMS_TO_TICKS(5000)) != pdTRUE ||
        xSemaphoreTake(s_shut_done, pdMS_TO_TICKS(15000)) != pdTRUE) {
        ESP_LOGW(TAG, "shutdown: storage busy, restarting anyway");
    }
}

/*
 * Write back completely written chunks. The checksum and the writes to the
 * sticks (most of the time) run without s_lock, so SFTP sessions go on
 * meanwhile; only taking the chunk and pointing the tree at it need the lock.
 */
static void write_back(uint32_t mount_id)
{
    for (int k = 0; k < WRITEBACK_BATCH; k++) {
        xSemaphoreTake(s_lock, portMAX_DELAY);
        int r = s_fs && mount_id == g_td.mounts ? denfs_wb_begin(s_fs) : 0;
        xSemaphoreGive(s_lock);
        if (r > 0) {
            /* s_fs stays: only this task unmounts (shutdown included) */
            denfs_wb_io(s_fs);
            xSemaphoreTake(s_lock, portMAX_DELAY);
            r = denfs_wb_end(s_fs);
            xSemaphoreGive(s_lock);
            r = r < 0 ? r : 1;
        }
        if (r < 0) {
            ESP_LOGW(TAG, "write-back failed (%d)", r);
        }
        if (r <= 0) {
            return;
        }
    }
}

/* Read ahead or write back for a session; see td_storage_io_hint(). */
static void on_hint(const usb_event_t *ev)
{
    if (ev->type == EV_WRITE_HINT) {
        write_back(ev->mount_id);
        return;
    }
    xSemaphoreTake(s_lock, portMAX_DELAY);
    if (s_fs && ev->mount_id == g_td.mounts) {
        /* The chunk the next read starts in, and the one after */
        denfs_prefetch(s_fs, ev->ino, ev->end);
        denfs_prefetch(s_fs, ev->ino, ev->end + DENFS_CHUNK_SIZE);
    }
    xSemaphoreGive(s_lock);
}

static void storage_task(void *arg)
{
    bool scrubbing = false;
    int64_t last_housekeeping = 0;
    for (;;) {
        no_sticks_watchdog();
        usb_event_t ev;
        /* While scrubbing, come back right away; SFTP gets the lock in between. */
        if (xQueueReceive(s_events, &ev, scrubbing ? pdMS_TO_TICKS(2) : pdMS_TO_TICKS(1000)) == pdTRUE) {
            switch (ev.type) {
            case EV_CONNECTED: on_connected(ev.address); break;
            case EV_DISCONNECTED: on_disconnected(ev.handle); break;
            case EV_SHUTDOWN:
                shutdown_storage_task();
                xSemaphoreGive(s_shut_done);
                vTaskSuspend(NULL); /* the chip restarts */
                break;
            default: on_hint(&ev); break;
            }
            /* Hints can come back to back: still keep up with housekeeping */
            if (!scrubbing && esp_timer_get_time() - last_housekeeping < 1000000) {
                continue;
            }
        }
        xSemaphoreTake(s_lock, portMAX_DELAY);
        housekeeping_locked(&scrubbing);
        xSemaphoreGive(s_lock);
        last_housekeeping = esp_timer_get_time();
    }
}

void td_storage_io_hint(void *ctx, uint32_t mount_id, uint64_t ino, uint64_t end, bool write)
{
    const usb_event_t ev = {
        .type = write ? EV_WRITE_HINT : EV_READ_HINT, .mount_id = mount_id, .ino = ino, .end = end};
    xQueueSend(s_events, &ev, 0); /* a hint, not a must: drop it if the queue is full */
}

denfs *td_storage_lock(uint32_t *mount_id)
{
    xSemaphoreTake(s_lock, portMAX_DELAY);
    if (mount_id) {
        *mount_id = g_td.mounts;
    }
    return s_fs;
}

void td_storage_unlock(void)
{
    xSemaphoreGive(s_lock);
}

bool td_storage_no_sticks_timed_out(void)
{
#if CONFIG_TD_NO_STICKS_RESTART_S > 0
    /* A restart in a row by the watchdog didn't bring one back: it won't. */
    return g_td.sticks_attached == 0 && s_wd_restarts > 0;
#else
    return false;
#endif
}

uint32_t td_storage_watchdog_restarts(void)
{
    return s_wd_restarts;
}

int td_storage_usb_devices(void)
{
    uint8_t addrs[8];
    int n = 0;
    return usb_host_device_addr_list_fill(sizeof(addrs), addrs, &n) == ESP_OK ? n : -1;
}

void td_storage_start(void)
{
    if (s_wd_magic != WD_MAGIC || esp_reset_reason() == ESP_RST_POWERON) {
        s_wd_magic = WD_MAGIC;
        s_wd_restarts = 0;
    }
    s_lock = xSemaphoreCreateMutex();
    for (int i = 0; i < MAX_STICKS; i++) {
        s_stick_io[i] = xSemaphoreCreateMutex();
    }
    s_events = xQueueCreate(EVENT_QUEUE_LEN, sizeof(usb_event_t));
    for (int i = 0; i < MAX_STICKS; i++) {
        s_writers[i].req = xQueueCreate(1, sizeof(write_req_t));
        s_writers[i].done = xSemaphoreCreateBinary();
        /* Stacks in PSRAM, like every task's that never writes flash: internal
         * RAM is for DMA and the network. */
        xTaskCreateWithCaps(writer_task, "stick_writer", 4096, (void *)(intptr_t)i, 5, NULL,
                            MALLOC_CAP_SPIRAM | MALLOC_CAP_8BIT);
    }

    const usb_host_config_t host_cfg = {.intr_flags = ESP_INTR_FLAG_LEVEL1};
    ESP_ERROR_CHECK(usb_host_install(&host_cfg));
    xTaskCreate(usb_host_task, "usb_host", 4096, NULL, 10, NULL);

    const msc_host_driver_config_t msc_cfg = {
        .create_backround_task = true,
        .task_priority = 5,
        .stack_size = 4096,
        .core_id = tskNO_AFFINITY,
        .callback = msc_event_cb,
    };
    ESP_ERROR_CHECK(msc_host_install(&msc_cfg));
    td_usb_rescue_start();
    s_shut_done = xSemaphoreCreateBinary();
    xTaskCreate(storage_task, "storage", 8192, NULL, 4, &s_task);
    esp_register_shutdown_handler(storage_shutdown);
    ESP_LOGI(TAG, "waiting for USB sticks");
}
