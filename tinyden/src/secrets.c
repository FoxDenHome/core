/*
 * Secrets baked in at build time (CI passes them from its secret store) and
 * remembered in NVS, so a build without them (a local serial flash) keeps
 * the last ones. Call from app_main only (not thread-safe).
 */
#include <string.h>

#include "esp_log.h"
#include "nvs.h"

#include "tinyden.h"

static const char *TAG = "secrets";

#define NVS_NAMESPACE "tinyden"
#define SECRET_MAX 2048 /* Kanidm API tokens are a few hundred bytes */
#define MAX_SECRETS 4

static struct {
    const char *key;
    char value[SECRET_MAX + 1];
} s_cache[MAX_SECRETS];

const char *td_secret(const char *nvs_key, const char *build_value)
{
    int slot = -1;
    for (int i = 0; i < MAX_SECRETS; i++) {
        if (s_cache[i].key && strcmp(s_cache[i].key, nvs_key) == 0) {
            return s_cache[i].value;
        }
        if (!s_cache[i].key && slot < 0) {
            slot = i;
        }
    }
    if (slot < 0) {
        return "";
    }
    s_cache[slot].key = nvs_key;
    char *out = s_cache[slot].value;
    out[0] = '\0';
    nvs_handle_t nvs;
    if (nvs_open(NVS_NAMESPACE, NVS_READWRITE, &nvs) != ESP_OK) {
        ESP_LOGE(TAG, "nvs open failed");
        return out;
    }
    size_t len = SECRET_MAX + 1;
    if (nvs_get_str(nvs, nvs_key, out, &len) != ESP_OK) {
        out[0] = '\0';
    }
    if (build_value && build_value[0] && strcmp(out, build_value) != 0) {
        if (strlen(build_value) > SECRET_MAX) {
            ESP_LOGE(TAG, "%s from the build is too long", nvs_key);
        } else if (nvs_set_str(nvs, nvs_key, build_value) == ESP_OK && nvs_commit(nvs) == ESP_OK) {
            ESP_LOGI(TAG, "stored %s from the build", nvs_key);
            strcpy(out, build_value);
        }
    }
    nvs_close(nvs);
    return out;
}
