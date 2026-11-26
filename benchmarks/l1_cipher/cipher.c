#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static const uint8_t SECRET_KEY[16] = {
    0x4B, 0x91, 0x2F, 0xC4, 0x7E, 0x18, 0xA3, 0x5D,
    0x60, 0xB7, 0x09, 0xE2, 0x3C, 0x84, 0xD1, 0xFA
};

static void custom_ksa(uint8_t s[256]) {
    for (int i = 0; i < 256; i++) {
        s[i] = (uint8_t)i;
    }
    uint8_t j = 0;
    for (int i = 0; i < 256; i++) {
        j = (uint8_t)(j + s[i] + SECRET_KEY[i % 16] + 0x3D);
        uint8_t tmp = s[i];
        s[i] = s[j];
        s[j] = tmp;
    }
}

static void transform_data(const uint8_t *in, size_t len, uint8_t *out) {
    uint8_t s[256];
    custom_ksa(s);
    uint8_t i = 0, j = 0;
    for (size_t idx = 0; idx < len; idx++) {
        i = (uint8_t)(i + 1);
        j = (uint8_t)(j + s[i]);
        uint8_t tmp = s[i];
        s[i] = s[j];
        s[j] = tmp;
        uint8_t k = (uint8_t)(s[(uint8_t)(s[i] + s[j])] ^ ((uint8_t)(i * 7 + j * 13)));
        out[idx] = (uint8_t)(in[idx] ^ k ^ 0xA5);
    }
}

int main(int argc, char **argv) {
    uint8_t buf[4096];
    size_t len = 0;

    if (argc >= 2) {
        size_t alen = strlen(argv[1]);
        if (alen > sizeof(buf)) {
            alen = sizeof(buf);
        }
        memcpy(buf, argv[1], alen);
        len = alen;
    } else {
        len = fread(buf, 1, sizeof(buf), stdin);
    }

    uint8_t out[4096];
    transform_data(buf, len, out);

    /* Output header: "RE1!" (52453121) + 2-byte big-endian length + ciphertext */
    printf("52453121%04x", (unsigned int)(len & 0xFFFF));
    for (size_t k = 0; k < len; k++) {
        printf("%02x", out[k]);
    }
    printf("\n");
    return 0;
}
