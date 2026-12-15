#pragma once
#include "route.h"

void radio_init(void);
void radio_poll(route_t *r, bridge_t *b, bool online, int64_t now);
void radio_manage(const char *line, char *reply);
bool radio_connected(void);
