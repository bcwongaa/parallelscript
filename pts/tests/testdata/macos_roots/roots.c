/* Linux/macOS surrogate test for the macOS Security.framework root-anchor loader in tls.c.
 * Compiles the actual load_macos_roots_with helper from tls.c with fake dlopen/dlsym
 * handles and verifies path/flag selection, valid DER parsing, bad-DER tolerance,
 * exact CFRelease balance, and fallback return values.
 */
#define MBEDTLS_USER_CONFIG_FILE "pts_mbedtls_config.h"
#define PTS_TEST_MACOS_ROOTS 1
#include "tls.c"

#include <dlfcn.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

typedef struct fake_cf {
  int kind; /* 1 = array, 2 = cert, 3 = data */
  const unsigned char *bytes;
  size_t len;
  int released;
} fake_cf;

static int sec_handle = 1;
static int cf_handle = 2;
static int live_refs = 0;
/* 0 = success, 1 = status_err (anchors=NULL), 2 = only_bad_der, 3 = sec_dlopen_fail,
 * 4 = status_ok_null_anchors, 5 = copy_data_null_on_first_cert, 6 = missing_symbol,
 * 7 = status_err_nonnull_anchors, 8 = cf_dlopen_fail, 9 = empty_array,
 * 10 = zero_len_or_null_bytes_data */
static int mode = 0;

static unsigned char *valid_der = NULL;
static size_t valid_der_len = 0;
static const unsigned char garbage_der[] = {0x30, 0x03, 0x01, 0x01, 0xff};

static fake_cf fake_certs[3];
static const void *array_items[3];
static fake_cf fake_array;
static fake_cf fake_data_slots[4];
static int fake_data_used = 0;

static void *fake_open(const char *path, int flags) {
  if (mode == 3) {
    return NULL;
  }
  if (flags != (RTLD_LAZY | RTLD_LOCAL)) {
    fprintf(stderr, "unexpected dlopen flags: %d\n", flags);
    _Exit(2);
  }
  if (strcmp(path, "/System/Library/Frameworks/Security.framework/Versions/A/Security") == 0) {
    return &sec_handle;
  }
  if (strcmp(path, "/System/Library/Frameworks/CoreFoundation.framework/Versions/A/CoreFoundation") == 0) {
    if (mode == 8) {
      return NULL;
    }
    return &cf_handle;
  }
  fprintf(stderr, "unexpected dlopen path: %s\n", path);
  _Exit(2);
}

static pts_os_status fake_copy_anchors(pts_cf_ref *anchors) {
  if (mode == 1) {
    *anchors = NULL;
    return -50;
  }
  if (mode == 4) {
    *anchors = NULL;
    return 0;
  }
  fake_array.kind = 1;
  fake_array.released = 0;
  live_refs++;
  *anchors = &fake_array;
  if (mode == 7) {
    return -50;
  }
  return 0;
}

static pts_cf_ref fake_copy_data(pts_cf_ref cert) {
  const fake_cf *c = (const fake_cf *)cert;
  if (c == NULL || c->kind != 2 || fake_data_used >= 4) {
    return NULL;
  }
  if (mode == 5 && c == &fake_certs[1]) {
    return NULL;
  }
  fake_cf *d = &fake_data_slots[fake_data_used++];
  d->kind = 3;
  d->bytes = c->bytes;
  d->len = c->len;
  d->released = 0;
  live_refs++;
  return d;
}

static pts_cf_index fake_array_count(pts_cf_ref array) {
  if (array != &fake_array) {
    return 0;
  }
  if (mode == 9) {
    return 0;
  }
  return mode == 2 ? 2 : 3;
}

static const void *fake_array_value(pts_cf_ref array, pts_cf_index idx) {
  if (array != &fake_array || idx < 0 || idx >= 3) {
    return NULL;
  }
  return array_items[idx];
}

static const unsigned char *fake_data_bytes(pts_cf_ref data) {
  const fake_cf *d = (const fake_cf *)data;
  if (d == NULL || d->kind != 3) {
    return NULL;
  }
  if (mode == 10 && d == &fake_data_slots[0]) {
    return NULL;
  }
  return d->bytes;
}

static pts_cf_index fake_data_len(pts_cf_ref data) {
  const fake_cf *d = (const fake_cf *)data;
  if (d == NULL || d->kind != 3) {
    return 0;
  }
  if (mode == 10 && d == &fake_data_slots[1]) {
    return 0;
  }
  return (pts_cf_index)d->len;
}

static void fake_release(pts_cf_ref ref) {
  fake_cf *obj = (fake_cf *)ref;
  if (obj == NULL || obj->released) {
    fprintf(stderr, "invalid or double CFRelease\n");
    _Exit(3);
  }
  obj->released = 1;
  live_refs--;
}

static void *fake_sym(void *handle, const char *name) {
  if (mode == 6 && strcmp(name, "CFDataGetLength") == 0) {
    return NULL;
  }
  if (handle == &sec_handle) {
    if (strcmp(name, "SecTrustCopyAnchorCertificates") == 0) return (void *)(uintptr_t)fake_copy_anchors;
    if (strcmp(name, "SecCertificateCopyData") == 0) return (void *)(uintptr_t)fake_copy_data;
  } else if (handle == &cf_handle) {
    if (strcmp(name, "CFArrayGetCount") == 0) return (void *)(uintptr_t)fake_array_count;
    if (strcmp(name, "CFArrayGetValueAtIndex") == 0) return (void *)(uintptr_t)fake_array_value;
    if (strcmp(name, "CFDataGetBytePtr") == 0) return (void *)(uintptr_t)fake_data_bytes;
    if (strcmp(name, "CFDataGetLength") == 0) return (void *)(uintptr_t)fake_data_len;
    if (strcmp(name, "CFRelease") == 0) return (void *)(uintptr_t)fake_release;
  }
  return NULL;
}

static int run_case(int m) {
  mode = m;
  live_refs = 0;
  fake_data_used = 0;
  mbedtls_x509_crt roots;
  mbedtls_x509_crt_init(&roots);
  bool ok = load_macos_roots_with(&roots, fake_open, fake_sym);
  bool has_cert = roots.raw.len > 0;
  mbedtls_x509_crt_free(&roots);
  printf("mode=%d ok=%d has_cert=%d live_refs=%d\n", m, ok ? 1 : 0, has_cert ? 1 : 0, live_refs);
  return 0;
}

int main(int argc, char **argv) {
  if (argc < 2) {
    fprintf(stderr, "usage: roots <cert.der>\n");
    return 2;
  }
  FILE *f = fopen(argv[1], "rb");
  if (!f) {
    perror("fopen");
    return 2;
  }
  if (fseek(f, 0, SEEK_END) != 0) {
    fclose(f);
    return 2;
  }
  long sz = ftell(f);
  if (sz <= 0 || fseek(f, 0, SEEK_SET) != 0) {
    fclose(f);
    return 2;
  }
  valid_der = malloc((size_t)sz);
  if (valid_der == NULL) {
    fclose(f);
    return 2;
  }
  valid_der_len = fread(valid_der, 1, (size_t)sz, f);
  fclose(f);
  if (valid_der_len != (size_t)sz) {
    free(valid_der);
    return 2;
  }

  fake_certs[1].kind = 2;
  fake_certs[1].bytes = garbage_der;
  fake_certs[1].len = sizeof garbage_der;
  fake_certs[2].kind = 2;
  fake_certs[2].bytes = valid_der;
  fake_certs[2].len = valid_der_len;

  array_items[0] = NULL;
  array_items[1] = &fake_certs[1];
  array_items[2] = &fake_certs[2];

  for (int m = 0; m <= 10; m++) {
    run_case(m);
  }
  free(valid_der);
  return 0;
}
