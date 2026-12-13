#pragma once
#include <stdint.h>

typedef struct HubWindow HubWindow;
HubWindow *hub_open(uintptr_t handle);
int hub_inhibit(HubWindow *);
int hub_state(HubWindow *);
void hub_restore(HubWindow *);
void hub_close(HubWindow *);
