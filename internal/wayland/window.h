#pragma once
#include "native.h"
#include <gtk/gtk.h>
#include <gdk/gdkwayland.h>
#include <wayland-client.h>

struct HubWindow {
    GtkWidget *widget;
    struct wl_display *display;
    struct wl_proxy *manager, *inhibitor;
    struct wl_subcompositor *sub;
    struct wl_proxy *viewporter;
    int state;
};

extern const struct wl_interface viewporter_iface;
struct wl_surface *hub_parent(HubWindow *);
void hub_destroy_proxy(struct wl_proxy *);
