#include "route.h"
#include <assert.h>
#include <stdio.h>
#include <string.h>

static unsigned reports;
static bool send_report(device_t dev, const input_t *s, int v, int h)
{
    (void)dev; (void)s; (void)v; (void)h;
    reports++;
    return true;
}

static route_t route;
static bridge_t bridge = {.send = send_report};
static int64_t now = 100;
static uint32_t generation = 1;

static void check(uint32_t session, uint32_t seq, const char *cmd, const char *want)
{
    char line[LINE_LIMIT+1], reply[REPLY_LIMIT];
    strcpy(line, cmd);
    route_tick(&route, &bridge, generation, true, now);
    if (session) route_ble(&route, &bridge, generation, session, seq, line, true, now, reply);
    else route_uart(&route, &bridge, line, true, now, reply);
    if (strcmp(reply, want)) {
        fprintf(stderr, "%s: got %s, want %s\n", cmd, reply, want);
        assert(0);
    }
}

int main(void)
{
    check(0,0,"KEYDOWN SHIFT","OK");
    check(17,1,"OPEN","ERR BUSY");
    check(0,0,"RELEASE","OK");
    check(17,1,"OPEN","OK");
    check(0,0,"PING","OK PONG");
    check(0,0,"KEY A","ERR BUSY");
    check(23,1,"OPEN","ERR BUSY");
    check(17,2,"ABS 10 20","OK");
    check(17,3,"DOWN LEFT","OK");
    unsigned n = reports;
    check(17,3,"KEY A","ERR SESSION");
    check(17,5,"KEY A","ERR SESSION");
    check(23,4,"KEY A","ERR SESSION");
    check(17,4,"BT FORGET","ERR SYNTAX");
    assert(reports == n && bridge.state.buttons);
    generation++;
    route_tick(&route, &bridge, generation, true, ++now);
    assert(reports == n+1 && !bridge.state.buttons && !bridge.state.positioned);
    check(17,5,"KEY A","ERR SESSION");
    check(23,1,"OPEN","OK");
    check(23,2,"KEYDOWN CTRL","OK");
    now += HOLD_MS;
    route_tick(&route, &bridge, generation, true, now);
    assert(!bridge.state.mods && route.session);
    now += 3100;
    check(0,0,"SIZE 1920 1080","OK");
    now += HOLD_MS;
    check(33,1,"OPEN","OK");
    check(33,2,"MOVE 10 20","ERR SIZE");
    check(33,3,"KEYDOWN CTRL","OK");
    check(33,4,"CLOSE","OK");
    assert(!route.session && !bridge.state.mods);
    check(0,0,"KEY A","OK");
    puts("route tests passed");
}
