// wolfSSL and wolfSSH build settings for tinyden, shared by the firmware and
// the Linux test server (both libraries include this file when
// WOLFSSL_USER_SETTINGS is defined). Only wolfCrypt is built: wolfSSH does
// its own protocol work, and Kanidm's HTTPS goes through ESP-IDF's esp-tls.
#pragma once

#define WOLFCRYPT_ONLY
#define WOLFSSL_WOLFSSH
#define WOLFSSL_KEY_GEN
#define WOLFSSL_BASE64_ENCODE
#define WOLFSSL_PUBLIC_MP

// Math: SP integer math, big enough for 4096-bit RSA user keys
#define WOLFSSL_SP_MATH_ALL
#define SP_INT_BITS 4096
#define WC_RSA_BLINDING
#define TFM_TIMING_RESISTANT
#define ECC_TIMING_RESISTANT

// Hashes and MACs
#define WOLFSSL_SHA384
#define WOLFSSL_SHA512
#define NO_MD4
#define NO_MD5 // wolfSSH doesn't offer hmac-md5
#define HAVE_HASHDRBG

// Ciphers: aes*-gcm@openssh.com, chacha20-poly1305@openssh.com and aes*-ctr
// with hmac-sha2. The firmware does AES-GCM on the P4's AES engine
// (src/hwcrypto.c) and then offers only that; ChaCha20-Poly1305 is the
// cheapest of the software ciphers for when it can't.
#define HAVE_AESGCM
#define GCM_TABLE_4BIT
#define WOLFSSL_AES_COUNTER
#define WOLFSSL_AES_DIRECT
#define HAVE_CHACHA
#define HAVE_POLY1305
#define NO_DES3
#define NO_RC4
#define NO_DSA
#define NO_PSK

// Key exchange: curve25519-sha256, ecdh-sha2-nistp*. No finite-field DH.
#define HAVE_CURVE25519
#define HAVE_ECC
#define HAVE_ECC384
#define HAVE_ECC521
#define ECC_SHAMIR
#define NO_DH

// Host key ssh-ed25519; user keys ssh-ed25519, ecdsa-sha2-nistp*, rsa-sha2-*
#define HAVE_ED25519
#define WOLFSSL_ED25519_STREAMING_VERIFY
#define WC_RSA_PSS

// No certificates are checked: skip the clock-dependent parts of ASN.1
#define NO_ASN_TIME

// wolfSSH
#define WOLFSSH_SFTP
#define WOLFSSH_USER_FILESYSTEM // myFilesystem.h in components/densftp
#define WOLFSSH_KEYGEN
#define NO_WOLFSSH_CLIENT
#define WOLFSSH_NO_DH // matches NO_DH above

#ifdef ESP_PLATFORM
#include <pthread.h> // wolfSSL's ESP-IDF thread types use it without including it
#define WOLFSSL_ESPIDF
#define FREERTOS
// wolfSSL's Espressif port doesn't know the P4, so it stays off. AES-GCM goes
// to the P4's AES engine through a crypto callback device instead
// (src/hwcrypto.c). wolfSSH asks for no device, so a find-device callback
// picks it.
#define WOLF_CRYPTO_CB
#define WOLF_CRYPTO_CB_FIND
#define NO_ESP32_CRYPT
#define NO_WOLFSSL_ESP32_CRYPT_HASH
#define NO_WOLFSSL_ESP32_CRYPT_AES
#define NO_WOLFSSL_ESP32_CRYPT_RSA_PRI
#define NO_WRITEV
#define WOLFSSL_SMALL_STACK
// Plain malloc rather than the Espressif port's wrappers: big buffers (SSH
// windows, RSA temporaries) may then go to PSRAM
#define NO_WOLFSSL_MEMORY
// Seeds come from esp_fill_random. The P4 has no radio, so main.c turns on
// the hardware entropy source (bootloader_random_enable) at boot and leaves
// it on; nothing in tinyden uses the ADC it shares.
#define CUSTOM_RAND_TYPE unsigned int
int tinyden_rand_seed(unsigned char *output, unsigned int sz);
#define CUSTOM_RAND_GENERATE_SEED tinyden_rand_seed
#endif
