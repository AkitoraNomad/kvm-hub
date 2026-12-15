#pragma once
#include <stdint.h>

typedef struct HubWindow HubWindow;
HubWindow *hub_open(uintptr_t handle);
int hub_inhibit(HubWindow *);
int hub_state(HubWindow *);
void hub_restore(HubWindow *);
void hub_close(HubWindow *);

typedef struct HubVideo HubVideo;
HubVideo *video_open(HubWindow *, int width, int height);
int video_draw(HubVideo *, const uint8_t *pixels, const float *matrix,
               int full, int sharpen, int x, int y, int width, int height);
void video_close(HubVideo *);
