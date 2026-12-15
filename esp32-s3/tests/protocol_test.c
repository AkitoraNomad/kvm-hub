#include "protocol.h"
#include <assert.h>
#include <stdio.h>
#include <string.h>

static bridge_t b;
static struct record {
    input_t state;
    device_t dev;
    int v, h;
} logbuf[64];
static unsigned count, fail_at;
static bool record(device_t dev, const input_t *s, int v, int h)
{
    assert(count < 64);
    logbuf[count++] = (struct record){*s, dev, v, h};
    return count != fail_at;
}

static void cmd(const char *input, const char *expected)
{
    char line[LINE_LIMIT+1], reply[REPLY_LIMIT];
    strcpy(line,input);
    execute(&b,line,true,100,reply);
    if (strcmp(reply,expected)) {
        fprintf(stderr,"%s -> %s, expected %s\n",input,reply,expected);
        assert(0);
    }
}

int main(void)
{
    b.send = record;
    cmd("PING","OK PONG");
    cmd("SIZE 1 200","ERR RANGE");
    cmd("MOVE 0 0","ERR SIZE");
    cmd("DOWN LEFT","ERR POSITION");
    cmd("ABS 32768 0","ERR RANGE");
    cmd("ABS 0 -1","ERR RANGE");
    cmd("ABS 010 9bad","ERR RANGE");
    cmd("KEYDOWN CTRL UNDEFINED","ERR KEY");
    cmd("KEY A B C D E F G","ERR ROLLOVER");
    cmd("SIZE 1920 1080","OK");
    cmd("MOVE 1920 0","ERR RANGE");
    assert(!count && !b.state.mods);
    cmd("move 0 0","OK");
    cmd("DOWN LEFT","OK");
    cmd("MOVE 1919 1079","OK");
    assert(count==3 && !logbuf[0].state.x && !logbuf[0].state.y);
    assert(logbuf[2].state.buttons==1 && b.state.x==32767 && b.state.y==32767);
    cmd("CLICK LEFT","ERR HELD");
    cmd("click RIGHT","OK");
    assert(logbuf[3].state.buttons==3 && logbuf[4].state.buttons==1);
    cmd("UP LEFT","OK");
    cmd("MOVE 960 540","OK");
    assert(b.state.x==16392 && b.state.y==16399);
    cmd("WHEEL -3 4","OK");
    assert(logbuf[7].v==-3 && logbuf[7].h==4 && logbuf[7].dev==POINTER);
    cmd("WHEEL -128","ERR RANGE");
    cmd("KEYDOWN CTRL","OK");
    cmd("KEY SHIFT A","OK");
    assert(logbuf[9].dev==KEYBOARD && logbuf[9].state.mods==3 &&
           logbuf[9].state.keys[0]==4 && b.state.mods==1 && !b.state.keys[0]);
    cmd("KEYUP CTRL","OK");
    cmd("KEYDOWN a b c d e f","OK");
    cmd("KEYUP c","OK");
    assert(b.state.keys[2]==7 && b.state.keys[5]==0);
    cmd("KEYDOWN #115","OK");
    cmd("KEYDOWN F13","ERR ROLLOVER");
    cmd("DOWN LEFT","OK");
    service(&b,true,2099);
    assert(b.state.buttons && b.state.keys[0]);
    service(&b,true,2100);
    assert(!b.state.buttons && !b.state.keys[0]);
    cmd("KEYDOWN RSHIFT","OK");
    fail_at = count+2;
    cmd("CLICK LEFT","ERR USB");
    assert(b.pending && b.state.buttons);
    service(&b,true,1000);
    assert(!b.pending && !b.state.buttons && !b.state.mods);
    cmd("DOWN LEFT","OK");
    fail_at = count+1;
    cmd("UP LEFT","ERR USB");
    assert(b.pending && b.state.buttons);
    service(&b,false,1100);
    assert(!b.state.positioned);
    service(&b,true,1200);
    assert(!b.state.buttons && !b.pending);
    cmd("ABS 2048 4096","OK");
    cmd("KEY F24","OK");
    assert(logbuf[count-2].state.keys[0]==115);
    cmd("KEYDOWN SHIFT","OK");
    cmd("KEYDOWN A","OK");
    fail_at=count+1;
    cmd("KEYUP A","ERR USB");
    service(&b,true,2000);
    assert(!b.state.mods && !b.state.keys[0]);
    cmd("ABS 100 200","OK");
    cmd("WHEEL 0 8","OK");
    assert(logbuf[count-1].dev==POINTER && logbuf[count-1].v==0 && logbuf[count-1].h==8);
    cmd("KEYDOWN A","OK");
    cmd("DOWN LEFT","OK");
    cmd("ABS 300 400","OK");
    assert(logbuf[count-1].dev==POINTER && b.state.buttons==1 && b.state.keys[0]==4);
    cmd("UP LEFT","OK");
    cmd("WHEEL -1","OK");
    assert(logbuf[count-1].dev==POINTER && !b.state.buttons && b.state.keys[0]==4);
    cmd("KEYUP A","OK");
    assert(logbuf[count-1].dev==KEYBOARD && !b.state.keys[0]);
    puts("PASS protocol, coordinates, drag, chords, timeout, USB recovery, mixed input");
}
