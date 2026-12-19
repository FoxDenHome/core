/*
 * AES-GCM for SSH on the P4's AES accelerator.
 *
 * Software AES-GCM was nearly all of the CPU time of a transfer (AES and
 * GHASH about half each) and capped SFTP at about 1 MiB/s. The P4's AES
 * engine does GCM in one pass over DMA, GHASH included, through ESP-IDF's
 * esp_aes_gcm_crypt_and_tag().
 *
 * wolfSSH asks wolfCrypt for no device (INVALID_DEVID), so this registers a
 * wolfCrypt crypto callback device and a find-device callback
 * (WOLF_CRYPTO_CB_FIND) that sends every cipher operation to it. The device
 * takes one-shot AES-128/256-GCM of at least HW_MIN_LEN bytes and answers
 * CRYPTOCB_UNAVAILABLE for anything else, which wolfCrypt then does in
 * software.
 *
 * The one-pass hardware path only takes buffers in internal DMA-capable RAM,
 * and wolfSSH's packet buffers are big enough to land in PSRAM, so each
 * packet is copied through an internal buffer. Copying is cheap next to the
 * cipher.
 *
 * At boot the device is checked against wolfCrypt's software GCM. If they
 * disagree it stays off and SSH keeps using software ciphers.
 */
#include <string.h>

#include "aes/esp_aes_gcm.h"
#include "esp_heap_caps.h"
#include "esp_log.h"
#include "freertos/FreeRTOS.h"
#include "freertos/semphr.h"

#include <wolfssl/wolfcrypt/settings.h>
#include <wolfssl/wolfcrypt/aes.h>
#include <wolfssl/wolfcrypt/cryptocb.h>
#include <wolfssl/wolfcrypt/error-crypt.h>
#include <wolfssl/wolfcrypt/wc_port.h>

#include "tinyden.h"

static const char *TAG = "hwcrypto";

#define DEV_ID 0x54444e01 /* "TDN" 1; anything but INVALID_DEVID */
/* Biggest packet taken in hardware: wolfSSH's 32 KiB of channel data plus
 * SSH framing. Bigger ones (rare: OpenSSH keeps channel data to the window
 * wolfSSH grants) go to software. */
#define BOUNCE_LEN (36 * 1024)
#define AAD_LEN 16 /* SSH's AAD is the 4-byte packet length */
/* Everything from one block up goes to the engine. Its fixed cost per
 * operation is about 85 us (key, GHASH key, DMA set-up); software takes 13 us
 * for 16 bytes in a loop, but during a transfer, with AES's tables (in flash)
 * pushed out of the cache by the data, a small packet (an SFTP status reply,
 * a window adjust) took about 300 us there. */
#define HW_MIN_LEN 16

/* esp_aes_gcm modes (mbedtls/private/gcm.h, not exported) */
#define GCM_DECRYPT 0
#define GCM_ENCRYPT 1

static SemaphoreHandle_t s_lock; /* guards the bounce buffers */
static uint8_t *s_buf;           /* BOUNCE_LEN, internal DMA-capable RAM */
static uint8_t *s_aad;           /* AAD_LEN, likewise */
static bool s_active;

static int find_device(int devId, int algoType)
{
    return algoType == WC_ALGO_TYPE_CIPHER ? DEV_ID : devId;
}

/* One AES-GCM operation in hardware. enc: tag is written; otherwise checked. */
static int gcm(const Aes *aes, bool enc, uint8_t *out, const uint8_t *in, word32 sz, const uint8_t *iv, word32 iv_sz,
               uint8_t *tag, word32 tag_sz, const uint8_t *aad, word32 aad_sz)
{
    /* No AES-192 in the P4's engine. Small packets are faster in software. */
    if ((aes->keylen != 16 && aes->keylen != 32) || sz < HW_MIN_LEN || sz > BOUNCE_LEN || aad_sz > AAD_LEN ||
        tag_sz < 4 || tag_sz > 16) {
        return CRYPTOCB_UNAVAILABLE;
    }
    esp_gcm_context ctx;
    esp_aes_gcm_init(&ctx);
    int ret = esp_aes_gcm_setkey(&ctx, 0, (const uint8_t *)aes->devKey, aes->keylen * 8);
    if (ret == 0) {
        xSemaphoreTake(s_lock, portMAX_DELAY);
        memcpy(s_buf, in, sz);
        if (aad_sz) {
            memcpy(s_aad, aad, aad_sz);
        }
        if (enc) {
            ret = esp_aes_gcm_crypt_and_tag(&ctx, GCM_ENCRYPT, sz, iv, iv_sz, s_aad, aad_sz, s_buf, s_buf, tag_sz,
                                            tag);
        } else {
            ret = esp_aes_gcm_auth_decrypt(&ctx, sz, iv, iv_sz, s_aad, aad_sz, tag, tag_sz, s_buf, s_buf);
        }
        if (ret == 0) {
            memcpy(out, s_buf, sz);
        }
        /* Plaintext of the packet; don't leave it lying around */
        memset(s_buf, 0, sz);
        xSemaphoreGive(s_lock);
    }
    esp_aes_gcm_free(&ctx); /* zeroes the key copy */
    if (ret != 0) {
        /* A bad tag on decrypt is the peer's problem, not the hardware's */
        return enc ? WC_HW_E : AES_GCM_AUTH_E;
    }
    return 0;
}

static int device(int devId, wc_CryptoInfo *info, void *ctx)
{
    if (info->algo_type != WC_ALGO_TYPE_CIPHER || info->cipher.type != WC_CIPHER_AES_GCM) {
        return CRYPTOCB_UNAVAILABLE;
    }
    if (info->cipher.enc) {
        const wc_CryptoCb_AesAuthEnc *e = &info->cipher.aesgcm_enc;
        return gcm(e->aes, true, e->out, e->in, e->sz, e->iv, e->ivSz, e->authTag, e->authTagSz, e->authIn,
                   e->authInSz);
    }
    const wc_CryptoCb_AesAuthDec *d = &info->cipher.aesgcm_dec;
    return gcm(d->aes, false, d->out, d->in, d->sz, d->iv, d->ivSz, (uint8_t *)d->authTag, d->authTagSz, d->authIn,
               d->authInSz);
}

/* AES-GCM through wolfCrypt: in software before the device is registered,
 * in hardware after. */
static int wc_gcm(const uint8_t *key, word32 key_sz, bool enc, uint8_t *out, const uint8_t *in, word32 sz,
                  const uint8_t *iv, uint8_t *tag, const uint8_t *aad)
{
    Aes aes;
    int ret = wc_AesInit(&aes, NULL, INVALID_DEVID);
    if (ret == 0) {
        ret = wc_AesGcmSetKey(&aes, key, key_sz);
    }
    if (ret == 0) {
        ret = enc ? wc_AesGcmEncrypt(&aes, out, in, sz, iv, 12, tag, 16, aad, 4)
                  : wc_AesGcmDecrypt(&aes, out, in, sz, iv, 12, tag, 16, aad, 4);
    }
    wc_AesFree(&aes);
    return ret;
}

/* Hardware against software: both key sizes; the smallest size the engine
 * takes, a small one and a big one, neither a whole number of blocks; and a
 * forged tag. */
#define TEST_SIZES 3
#define TEST_MAX 1037
static const word32 s_test_sizes[TEST_SIZES] = {HW_MIN_LEN, 37, TEST_MAX};

static bool self_test(bool hw, uint8_t (*ct)[TEST_MAX], uint8_t (*tags)[16])
{
    static const word32 key_sizes[2] = {16, 32};
    uint8_t key[32], iv[12], aad[4] = {0, 0, 4, 13};
    uint8_t *pt = malloc(TEST_MAX), *buf = malloc(TEST_MAX);
    bool ok = pt && buf;
    for (int t = 0; ok && t < 2 * TEST_SIZES; t++) {
        const int k = t % 2;
        const word32 sz = s_test_sizes[t / 2];
        /* Same inputs both times: a fixed pattern */
        for (int i = 0; i < 32; i++) {
            key[i] = (uint8_t)(i * 7 + k);
        }
        for (int i = 0; i < 12; i++) {
            iv[i] = (uint8_t)(i * 13 + 1);
        }
        for (word32 i = 0; i < sz; i++) {
            pt[i] = (uint8_t)(i * 31 + k);
        }
        uint8_t tag[16];
        if (wc_gcm(key, key_sizes[k], true, buf, pt, sz, iv, tag, aad) != 0) {
            ok = false;
        } else if (!hw) {
            memcpy(ct[t], buf, sz);
            memcpy(tags[t], tag, 16);
        } else if (memcmp(ct[t], buf, sz) != 0 || memcmp(tags[t], tag, 16) != 0) {
            ESP_LOGE(TAG, "AES-%lu-GCM encrypt of %lu bytes differs from software", (unsigned long)key_sizes[k] * 8,
                     (unsigned long)sz);
            ok = false;
        } else if (wc_gcm(key, key_sizes[k], false, buf, ct[t], sz, iv, tag, aad) != 0 || memcmp(buf, pt, sz) != 0) {
            ESP_LOGE(TAG, "AES-%lu-GCM decrypt of %lu bytes failed", (unsigned long)key_sizes[k] * 8, (unsigned long)sz);
            ok = false;
        } else {
            tag[0] ^= 1;
            if (wc_gcm(key, key_sizes[k], false, buf, ct[t], sz, iv, tag, aad) == 0) {
                ESP_LOGE(TAG, "AES-%lu-GCM accepted a bad tag", (unsigned long)key_sizes[k] * 8);
                ok = false;
            }
        }
    }
    free(pt);
    free(buf);
    return ok;
}

void td_hwcrypto_start(void)
{
    static uint8_t ct[2 * TEST_SIZES][TEST_MAX], tags[2 * TEST_SIZES][16];
    /* Before anything here: wolfCrypt_Init() sets up the crypto callback
     * device table (every slot INVALID_DEVID), and until then registering
     * finds no free slot. wolfSSH_Init() calls it too, but only later, in
     * td_sftp_start(); it's refcounted, so that call won't clear the table. */
    int ret = wolfCrypt_Init();
    if (ret != 0) {
        ESP_LOGE(TAG, "wolfCrypt_Init: %d; AES-GCM stays in software", ret);
        return;
    }
    s_lock = xSemaphoreCreateMutex();
    s_buf = heap_caps_aligned_alloc(64, BOUNCE_LEN, MALLOC_CAP_DMA | MALLOC_CAP_INTERNAL);
    s_aad = heap_caps_aligned_alloc(64, AAD_LEN, MALLOC_CAP_DMA | MALLOC_CAP_INTERNAL);
    if (!s_lock || !s_buf || !s_aad) {
        ESP_LOGE(TAG, "no memory; AES-GCM stays in software");
        return;
    }
    if (!self_test(false, ct, tags)) {
        ESP_LOGE(TAG, "software AES-GCM failed; AES-GCM stays in software");
        return;
    }
    ret = wc_CryptoCb_RegisterDevice(DEV_ID, device, NULL);
    if (ret != 0) {
        ESP_LOGE(TAG, "can't register the device (%d); AES-GCM stays in software", ret);
        return;
    }
    wc_CryptoCb_SetDeviceFindCb(find_device);
    if (!self_test(true, ct, tags)) {
        wc_CryptoCb_SetDeviceFindCb(NULL);
        wc_CryptoCb_UnRegisterDevice(DEV_ID);
        ESP_LOGE(TAG, "hardware AES-GCM failed its self-test; AES-GCM stays in software");
        return;
    }
    s_active = true;
    ESP_LOGI(TAG, "AES-GCM in hardware");
}

bool td_hwcrypto_active(void)
{
    return s_active;
}
