#pragma once

#include <stdbool.h>
#include <stdint.h>

#define LINE_LIMIT 96
#define REPLY_LIMIT 128
#define HOLD_MS 2000

typedef struct {
    uint8_t mods, keys[6], buttons;
    uint16_t x, y;
    bool positioned;
} input_t;

typedef enum { KEYBOARD = 1, POINTER = 2 } device_t;
typedef bool (*send_fn)(device_t device, const input_t *state, int wheel, int pan);

typedef struct {
    input_t state;
    uint32_t width, height;
    int64_t deadline;
    bool pending;
    send_fn send;
} bridge_t;

// line is modified during parsing. Responses never include the line delimiter.
void execute(bridge_t *b, char *line, bool online, int64_t now, char reply[REPLY_LIMIT]);
void service(bridge_t *b, bool online, int64_t now);
