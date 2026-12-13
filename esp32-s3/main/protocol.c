#include "protocol.h"

#include <errno.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <strings.h>

static bool eq(const char *a, const char *b) { return strcasecmp(a, b) == 0; }

static bool number(const char *s, long lo, long hi, int *out)
{
    char *end;
    errno = 0;
    long v = strtol(s, &end, 10);
    if (errno || end == s || *end || v < lo || v > hi) return false;
    *out = (int)v;
    return true;
}

static int keycode(const char *s)
{
    static const struct { const char *name; int code; } names[] = {
        {"ENTER",40},{"ESC",41},{"BACKSPACE",42},{"TAB",43},{"SPACE",44},
        {"-",45},{"=",46},{"[",47},{"]",48},{"\\",49},{";",51},{"'",52},
        {"`",53},{",",54},{".",55},{"/",56},{"CAPSLOCK",57},
        {"PRINTSCREEN",70},{"SCROLLLOCK",71},{"PAUSE",72},{"INSERT",73},
        {"HOME",74},{"PAGEUP",75},{"DELETE",76},{"END",77},{"PAGEDOWN",78},
        {"RIGHT",79},{"LEFT",80},{"DOWN",81},{"UP",82},{"NUMLOCK",83},
        {"CTRL",224},{"SHIFT",225},{"ALT",226},{"GUI",227},{"WIN",227},
        {"LCTRL",224},{"LSHIFT",225},{"LALT",226},{"LGUI",227},
        {"RCTRL",228},{"RSHIFT",229},{"RALT",230},{"RGUI",231}
    };
    if (*s && !s[1]) {
        if (*s >= 'A' && *s <= 'Z') return *s - 'A' + 4;
        if (*s >= 'a' && *s <= 'z') return *s - 'a' + 4;
        if (*s >= '1' && *s <= '9') return *s - '1' + 30;
        if (*s == '0') return 39;
    }
    int n;
    if ((*s == 'F' || *s == 'f') && number(s+1, 1, 24, &n))
        return n <= 12 ? n+57 : n+91;
    if (*s == '#' && number(s+1, 4, 231, &n)) return n;
    for (unsigned i = 0; i < sizeof names / sizeof names[0]; i++)
        if (eq(s,names[i].name)) return names[i].code;
    return 0;
}

static int button(const char *s)
{
    const char *names[] = {"LEFT","RIGHT","MIDDLE","BACK","FORWARD"};
    for (int i = 0; i < 5; i++) if (eq(s, names[i])) return 1 << i;
    return 0;
}

static bool held(const input_t *s)
{
    return s->buttons || s->mods || s->keys[0];
}

// Remember states that may have reached the host even if USB completion timed out.
static bool emit(bridge_t *b, device_t d, const input_t *s, int wheel, int pan)
{
    if (!b->send(d, s, wheel, pan)) {
        if (d == POINTER && s->buttons) {
            b->state.buttons |= s->buttons;
            b->state.x = s->x;
            b->state.y = s->y;
        } else if (d == KEYBOARD && (s->mods || s->keys[0])) {
            b->state.mods |= s->mods;
            if (s->keys[0]) memcpy(b->state.keys, s->keys, sizeof s->keys);
        }
        b->pending = held(&b->state);
        return false;
    }
    b->state = *s;
    return true;
}

static bool release(bridge_t *b)
{
    input_t s = b->state;
    if (s.mods || s.keys[0]) {
        s.mods = 0;
        memset(s.keys, 0, sizeof s.keys);
        if (!emit(b, KEYBOARD, &s, 0, 0)) return false;
    }
    if (s.buttons) {
        s.buttons = 0;
        if (!emit(b, POINTER, &s, 0, 0)) return false;
    }
    b->pending = false;
    return true;
}

void service(bridge_t *b, bool online, int64_t now)
{
    if (!online) {
        b->pending = held(&b->state);
        b->state.positioned = false;
    } else if (b->pending || (held(&b->state) && now >= b->deadline)) {
        release(b);
    }
}

static int scale(int p, uint32_t size)
{
    // Endpoint-preserving round-to-nearest. The largest size is 32768.
    return ((uint32_t)p * 32767 + (size - 1)/2) / (size - 1);
}

static const char *command(bridge_t *b, int n, char **a, bool online, int64_t now,
                           char *reply)
{
    const char *cmd = a[0];
    input_t old = b->state, s = old;
    int x, y;
    if (eq(cmd, "PING") && n == 1) return "OK PONG";
    if (eq(cmd, "STATUS") && n == 1) {
        snprintf(reply, REPLY_LIMIT,
                 "OK USB=%d SIZE=%lu,%lu POS=%d,%d BUTTONS=%u MODS=%u KEYS=%u PENDING=%d",
                 online, (unsigned long)b->width, (unsigned long)b->height,
                 s.positioned ? s.x : -1, s.positioned ? s.y : -1, s.buttons, s.mods,
                 s.keys[0] != 0, b->pending);
        return NULL;
    }
    if (eq(cmd, "SIZE") && n == 3) {
        if (!number(a[1],2,32768,&x) || !number(a[2],2,32768,&y)) return "ERR RANGE";
        b->width = x;
        b->height = y;
        return "OK";
    }
    if (!online) return "ERR USB";
    if (eq(cmd, "RELEASE") && n == 1) return release(b) ? "OK" : "ERR USB";
    if (b->pending) return "ERR USB";

    device_t device = POINTER;
    bool tap = false;
    int wheel = 0, pan = 0;
    if (eq(cmd, "KEEP") && n == 1) {
        b->deadline = now + HOLD_MS;
        return "OK";
    } else if ((eq(cmd,"MOVE") || eq(cmd,"ABS")) && n == 3) {
        bool pixels = eq(cmd,"MOVE");
        if (pixels && !b->width) return "ERR SIZE";
        if (!number(a[1],0,pixels ? b->width-1 : 32767,&x) ||
            !number(a[2],0,pixels ? b->height-1 : 32767,&y)) return "ERR RANGE";
        s.x = pixels ? scale(x,b->width) : x;
        s.y = pixels ? scale(y,b->height) : y;
        s.positioned = true;
    } else if ((eq(cmd,"DOWN") || eq(cmd,"UP") || eq(cmd,"CLICK")) && n == 2) {
        int mask = button(a[1]);
        if (!mask) return "ERR BUTTON";
        if (!s.positioned) return "ERR POSITION";
        tap = eq(cmd,"CLICK");
        if (tap && (s.buttons & mask)) return "ERR HELD";
        if (eq(cmd,"UP")) s.buttons &= ~mask;
        else s.buttons |= mask;
    } else if (eq(cmd,"WHEEL") && (n == 2 || n == 3)) {
        if (!number(a[1],-127,127,&wheel) ||
            (n == 3 && !number(a[2],-127,127,&pan))) return "ERR RANGE";
        if (!s.positioned) return "ERR POSITION";
    } else if ((eq(cmd,"KEY") || eq(cmd,"KEYDOWN") || eq(cmd,"KEYUP")) && n >= 2) {
        device = KEYBOARD;
        tap = eq(cmd,"KEY");
        bool up = eq(cmd,"KEYUP");
        for (int j = 1; j < n; j++) {
            int code = keycode(a[j]);
            if (!code) return "ERR KEY";
            if (code >= 224) {
                uint8_t mask = 1u << (code - 224);
                if (tap && (s.mods & mask)) return "ERR HELD";
                if (up) s.mods &= ~mask;
                else s.mods |= mask;
            } else {
                int i = 0;
                while (i < 6 && s.keys[i] && s.keys[i] != code) i++;
                if (up) {
                    if (i < 6 && s.keys[i]) {
                        memmove(s.keys+i, s.keys+i+1, 5-i);
                        s.keys[5] = 0;
                    }
                } else {
                    if (i == 6) return "ERR ROLLOVER";
                    if (tap && s.keys[i]) return "ERR HELD";
                    s.keys[i] = code;
                }
            }
        }
    } else return "ERR SYNTAX";

    if (!emit(b,device,&s,wheel,pan)) return "ERR USB";
    if (tap && !emit(b,device,&old,0,0)) return "ERR USB";
    b->deadline = now + HOLD_MS;
    return "OK";
}

void execute(bridge_t *b, char *line, bool online, int64_t now, char reply[REPLY_LIMIT])
{
    char *args[15], *save;
    int n = 0;
    for (char *s = strtok_r(line," \t",&save); s; s = strtok_r(NULL," \t",&save)) {
        if (n == 15) { strcpy(reply,"ERR SYNTAX"); return; }
        args[n++] = s;
    }
    const char *msg = n ? command(b,n,args,online,now,reply) : "ERR SYNTAX";
    if (msg) snprintf(reply,REPLY_LIMIT,"%s",msg);
}
