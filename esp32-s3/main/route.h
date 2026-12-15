#pragma once
#include "protocol.h"

#define HEADER_LEN 8
typedef struct {
    uint32_t generation, session, sequence;
    int64_t deadline, uart_until;
} route_t;

// The USB worker is the sole owner of both the router and the protocol state.
void route_tick(route_t *r, bridge_t *b, uint32_t generation, bool online, int64_t now);
void route_uart(route_t *r, bridge_t *b, char *line, bool online, int64_t now, char *reply);
void route_ble(route_t *r, bridge_t *b, uint32_t generation, uint32_t session, uint32_t seq,
               char *line, bool online, int64_t now, char *reply);
