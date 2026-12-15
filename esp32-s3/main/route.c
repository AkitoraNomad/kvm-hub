#include "route.h"
#include <string.h>
#include <strings.h>

static void drop(route_t *r, bridge_t *b, bool online, int64_t now)
{
    r->session = 0;
    b->deadline = now;
    service(b, online, now);
    b->state.positioned = false;
    b->width = b->height = 0;
}

void route_tick(route_t *r, bridge_t *b, uint32_t generation, bool online, int64_t now)
{
    if (r->session && (generation != r->generation || now >= r->deadline))
        drop(r, b, online, now);
    else
        service(b, online, now);
}

void route_uart(route_t *r, bridge_t *b, char *line, bool online, int64_t now, char *reply)
{
    if (!strcasecmp(line, "PING")) { strcpy(reply, "OK PONG"); return; }
    if (r->session) { strcpy(reply, "ERR BUSY"); return; }
    bool status = !strcasecmp(line, "STATUS");
    bool release = !strcasecmp(line, "RELEASE");
    execute(b, line, online, now, reply);
    if (!status && !strncmp(reply, "OK", 2))
        r->uart_until = release ? 0 : now + HOLD_MS;
}

void route_ble(route_t *r, bridge_t *b, uint32_t generation, uint32_t session, uint32_t seq,
               char *line, bool online, int64_t now, char *reply)
{
    if (!strcmp(line, "OPEN") && session && seq == 1) {
        if (r->session || now < r->uart_until || b->pending || b->state.buttons ||
            b->state.mods || b->state.keys[0]) { strcpy(reply, "ERR BUSY"); return; }
        b->state.positioned = false;
        b->width = b->height = 0;
        r->session = session;
        r->generation = generation;
        r->sequence = 0;
    }
    if (!session || session != r->session || generation != r->generation ||
        !seq || seq != r->sequence + 1) {
        strcpy(reply, "ERR SESSION");
        return;
    }
    r->sequence = seq;
    // A live Go session polls STATUS once per second. This covers a client
    // crash even if the OS keeps the underlying BLE link alive.
    r->deadline = now + 5000;
    if (!strcmp(line, "OPEN")) {
        strcpy(reply, "OK");
    } else if (!strcmp(line, "CLOSE")) {
        drop(r, b, online, now);
        strcpy(reply, "OK");
    } else {
        execute(b, line, online, now, reply);
    }
}
