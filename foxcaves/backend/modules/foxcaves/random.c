#include <lauxlib.h>
#include <lua.h>
#include <math.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include <sys/random.h>

#define CHARSET                                                                \
  "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"                                           \
  "IOabcdefghijklmnopqrstuvwxyz01_-"
#define DEFAULT_CHARS_MASK (64 - 1)
#define DISTINCT_CHARS_MASK (32 - 1)

struct rand_ints {
  uint16_t a;
  uint16_t b;
  uint16_t c;
};

struct uuid_split {
  // 4, 2, 2, 2, 6
  uint32_t a;
  uint16_t b;
  uint16_t c;
  uint16_t d;
  uint64_t e;
};

static int getrandom_full(void *res, ssize_t len) {
  ssize_t got_len;
  do {
    got_len = getrandom(res, len, 0);
    if (got_len < 1) {
      return 0;
    }

    res += got_len;
    len -= got_len;
  } while (len > 0);

  return 1;
}

static lua_Integer random_do(lua_State *L, char **res) {
  const lua_Integer len = luaL_checkinteger(L, 1);
  if (len <= 0) {
    lua_pushliteral(L, "Length must be positive integer");
    lua_error(L);
    return -1;
  }

  char *buf = malloc(len);
  if (!buf) {
    lua_pushliteral(L, "Got error from malloc");
    lua_error(L);
    return -1;
  }

  if (!getrandom_full(buf, len)) {
    free(buf);
    lua_pushliteral(L, "Got error from getrandom");
    lua_error(L);
    return -1;
  }

  *res = buf;
  return len;
}

int random_bytes(lua_State *L) {
  char *res = NULL;
  const lua_Integer len = random_do(L, &res);
  if (!res) {
    return 1;
  }

  lua_pushlstring(L, res, len);
  free(res);
  return 1;
}

int random_string(lua_State *L) {
  char *res = NULL;
  const lua_Integer len = random_do(L, &res);
  if (!res) {
    return 0;
  }

  const char chars_mask =
      lua_toboolean(L, 2) ? DISTINCT_CHARS_MASK : DEFAULT_CHARS_MASK;
  for (lua_Integer i = 0; i < len; i++) {
    res[i] = CHARSET[res[i] & chars_mask];
  }

  lua_pushlstring(L, res, len);
  free(res);
  return 1;
}

int random_number(lua_State *L) {
  int returnFloat = 1;
  int min = 0;
  int max = 1;

  if (lua_isnumber(L, 1)) {
    returnFloat = 0;
    if (lua_isnumber(L, 2)) {
      min = (int)lua_tonumber(L, 1);
      max = (int)lua_tonumber(L, 2);
      if (lua_isboolean(L, 3)) {
        returnFloat = lua_toboolean(L, 3);
      }
    } else {
      min = 1;
      max = (int)lua_tonumber(L, 1);
    }
  }

  if (returnFloat) {
    struct rand_ints s;
    if (!getrandom_full(&s, sizeof(struct rand_ints))) {
      lua_pushliteral(L, "Got error from getrandom");
      lua_error(L);
      return 1;
    }

    double num = ldexp(s.a, -48) + ldexp(s.b, -32) + ldexp(s.c, -16);

    if (min == 0) {
      if (max != 1) {
        num *= max;
      }
    } else {
      num = (num * (max - min)) + min;
    }

    lua_pushnumber(L, num);
    return 1;
  }

  int wholeNum;
  size_t res = getrandom(&wholeNum, sizeof(int), 0);
  if (res != sizeof(int)) {
    lua_pushliteral(L, "Got error from getrandom");
    lua_error(L);
    return 1;
  }

  if (wholeNum < 0) {
    wholeNum *= -1;
  }

  max++;
  if (min == 0) {
    wholeNum %= max;
  } else {
    wholeNum = ((wholeNum - min) % (max - min)) + min;
  }

  lua_pushinteger(L, wholeNum);
  return 1;
}

int random_uuid_v4(lua_State *L) {
  struct uuid_split u;
  if (!getrandom_full(&u, sizeof(struct uuid_split))) {
    lua_pushliteral(L, "Got error from getrandom");
    lua_error(L);
    return 1;
  }

  u.c = (u.c & 0x0FFF) | 0x4000;
  u.d = (u.d & 0x3FFF) | 0x8000;
  u.e &= 0xFFFFFFFFFFFFL;

  char res[64];
  snprintf(res, 64, "%08x-%04hx-%04hx-%04hx-%012lx", u.a, u.b, u.c, u.d, u.e);
  lua_pushstring(L, res);
  return 1;
}

static const struct luaL_Reg functions[] = {{"bytes", random_bytes},
                                            {"string", random_string},
                                            {"number", random_number},
                                            {"uuid_v4", random_uuid_v4},
                                            {NULL, NULL}};

int luaopen_foxcaves_random(lua_State *L) {
  luaL_register(L, "foxcaves_random", functions);
  return 1;
}
