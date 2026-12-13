//go:build linux && cgo

#include "window.h"
#include <stdlib.h>
#include <string.h>

// Wire descriptors for keyboard-shortcuts-inhibit-unstable-v1. Keeping the
// v1 subset here avoids requiring wayland-protocols and a code generator.
static const struct wl_message destroy = {"destroy", "", NULL};
static const struct wl_message lock_events[] = {
    {"active", "", NULL}, {"inactive", "", NULL}
};
static const struct wl_interface lock_iface = {
    "zwp_keyboard_shortcuts_inhibitor_v1", 1, 1, &destroy, 2, lock_events
};
static const struct wl_interface *lock_args[] = {
    &lock_iface, &wl_surface_interface, &wl_seat_interface
};
static const struct wl_message manager_ops[] = {
    {"destroy", "", NULL}, {"inhibit_shortcuts", "noo", lock_args}
};
static const struct wl_interface manager_iface = {
    "zwp_keyboard_shortcuts_inhibit_manager_v1", 1, 2, manager_ops, 0, NULL
};

static void global(void *data, struct wl_registry *registry, uint32_t id,
                   const char *name, uint32_t version) {
    HubWindow *w = data;
    if (!w->manager && !strcmp(name, manager_iface.name))
        w->manager = wl_registry_bind(registry, id, &manager_iface, 1);
    if (!w->sub && !strcmp(name, wl_subcompositor_interface.name))
        w->sub = wl_registry_bind(registry, id, &wl_subcompositor_interface, 1);
    if (!w->viewporter && !strcmp(name, viewporter_iface.name))
        w->viewporter = wl_registry_bind(registry, id, &viewporter_iface, 1);
}

static void removed(void *data, struct wl_registry *r, uint32_t id) {}
static const struct wl_registry_listener registry_listener = {global, removed};

void hub_destroy_proxy(struct wl_proxy *p) {
    if (p) wl_proxy_marshal_flags(p, 0, NULL, 1, WL_MARSHAL_FLAG_DESTROY);
}

HubWindow *hub_open(uintptr_t handle) {
    if (!handle) return NULL;
    GtkWidget *widget = GTK_WIDGET(handle);
    GdkDisplay *gd = gtk_widget_get_display(widget);
    if (!GDK_IS_WAYLAND_DISPLAY(gd)) return NULL;

    HubWindow *w = calloc(1, sizeof(*w));
    if (!w) return NULL;
    w->widget = widget;
    g_object_add_weak_pointer(G_OBJECT(widget), (gpointer *)&w->widget);
    w->display = gdk_wayland_display_get_wl_display(gd);
    // Only dispatch our registry during discovery. A default-queue roundtrip
    // could re-enter GTK's draw/input handlers while Go is building the UI.
    struct wl_event_queue *q = wl_display_create_queue(w->display);
    struct wl_registry *registry = wl_display_get_registry(w->display);
    if (!q || !registry) {
        if (q) wl_event_queue_destroy(q);
        if (registry) wl_registry_destroy(registry);
        hub_close(w);
        return NULL;
    }
    wl_proxy_set_queue((struct wl_proxy *)registry, q);
    wl_registry_add_listener(registry, &registry_listener, w);
    int ok = wl_display_roundtrip_queue(w->display, q);
    if (w->manager) wl_proxy_set_queue(w->manager, NULL);
    if (w->sub) wl_proxy_set_queue((struct wl_proxy *)w->sub, NULL);
    if (w->viewporter) wl_proxy_set_queue(w->viewporter, NULL);
    wl_registry_destroy(registry);
    wl_event_queue_destroy(q);
    if (ok < 0) {
        hub_close(w);
        return NULL;
    }
    return w;
}

struct wl_surface *hub_parent(HubWindow *w) {
    GdkWindow *g = w->widget ? gtk_widget_get_window(w->widget) : NULL;
    return g ? gdk_wayland_window_get_wl_surface(g) : NULL;
}

static void active(void *data, struct wl_proxy *p) {
    // A revoked grant stays revoked until the user explicitly reacquires.
    HubWindow *w = data;
    if (w->state == 1) w->state = 2;
}

static void inactive(void *data, struct wl_proxy *p) {
    ((HubWindow *)data)->state = 3;
}

static void (*lock_listener[])(void) = {(void (*)(void))active, (void (*)(void))inactive};

int hub_inhibit(HubWindow *w) {
    if (!w || !w->manager || !w->widget) return 0;
    if (w->inhibitor) return w->state;
    struct wl_surface *surface = hub_parent(w);
    GdkSeat *seat = gdk_display_get_default_seat(gtk_widget_get_display(w->widget));
    if (!surface || !seat || !gtk_window_is_active(GTK_WINDOW(w->widget))) return 0;
    struct wl_seat *s = gdk_wayland_seat_get_wl_seat(seat);
    if (!s) return 0;
    w->inhibitor = wl_proxy_marshal_flags(w->manager, 1, &lock_iface, 1, 0,
                                        NULL, surface, s);
    if (!w->inhibitor) return 0;
    wl_proxy_add_listener(w->inhibitor, lock_listener, w);
    wl_display_flush(w->display);
    return w->state = 1;
}

int hub_state(HubWindow *w) { return w ? w->state : 0; }

void hub_restore(HubWindow *w) {
    if (!w || !w->inhibitor) return;
    hub_destroy_proxy(w->inhibitor);
    w->inhibitor = NULL;
    w->state = 0;
    wl_display_flush(w->display);
}

void hub_close(HubWindow *w) {
    hub_restore(w);
    hub_destroy_proxy(w->manager);
    hub_destroy_proxy(w->viewporter);
    if (w->sub) wl_subcompositor_destroy(w->sub);
    if (w->widget)
        g_object_remove_weak_pointer(G_OBJECT(w->widget), (gpointer *)&w->widget);
    free(w);
}
