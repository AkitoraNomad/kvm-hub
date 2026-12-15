//go:build linux && cgo

#include "window.h"
#include <wayland-egl.h>
#include <EGL/egl.h>
#include <EGL/eglext.h>
#include <GLES2/gl2.h>
#include <stdlib.h>

// wp_viewporter v1 scales the RGB result at composition time. The video
// buffer and fragment workload stay at source resolution even on HiDPI.
static const struct wl_message viewport_ops[] = {
    {"destroy", "", NULL}, {"set_source", "ffff", NULL}, {"set_destination", "ii", NULL}
};
static const struct wl_interface viewport_iface = {
    "wp_viewport", 1, 3, viewport_ops, 0, NULL
};
static const struct wl_interface *viewport_args[] = {&viewport_iface, &wl_surface_interface};
static const struct wl_message viewporter_ops[] = {
    {"destroy", "", NULL}, {"get_viewport", "no", viewport_args}
};
const struct wl_interface viewporter_iface = {
    "wp_viewporter", 1, 2, viewporter_ops, 0, NULL
};

struct HubVideo {
    HubWindow *window;
    struct wl_surface *surface;
    struct wl_subsurface *sub;
    struct wl_proxy *viewport;
    struct wl_egl_window *drawable;
    EGLDisplay display;
    EGLContext context;
    EGLSurface target;
    int width, height;
    int dx, dy, dw, dh;
    GLint matrix, levels, sharpen;
    GLuint program;
};

// GTK may already be drawing using OpenGL when we enter. Keep its binding
// and surfaces intact, and never terminate the display shared with GDK.
struct Binding {
    EGLenum api;
    EGLDisplay display;
    EGLContext context;
    EGLSurface draw, read;
};

static struct Binding save_binding(void) {
    return (struct Binding){eglQueryAPI(), eglGetCurrentDisplay(), eglGetCurrentContext(),
                            eglGetCurrentSurface(EGL_DRAW), eglGetCurrentSurface(EGL_READ)};
}

static void restore_binding(HubVideo *v, struct Binding b) {
    if (b.context) {
        eglBindAPI(b.api);
        eglMakeCurrent(b.display, b.draw, b.read, b.context);
    } else {
        eglMakeCurrent(v->display, EGL_NO_SURFACE, EGL_NO_SURFACE, EGL_NO_CONTEXT);
        eglBindAPI(b.api);
    }
}

static GLuint compile(GLenum type, const char *source) {
    GLuint shader = glCreateShader(type);
    glShaderSource(shader, 1, &source, NULL);
    glCompileShader(shader);
    GLint ok;
    glGetShaderiv(shader, GL_COMPILE_STATUS, &ok);
    if (ok) return shader;
    glDeleteShader(shader);
    return 0;
}

static int init_gl(HubVideo *v) {
    const char *vertex =
        "attribute vec2 pos; void main(){gl_Position=vec4(pos,0.,1.);}";
    // gl_FragCoord is bottom-up. Sample the centre of each packed pair.
    const char *fragment =
        "precision highp float; uniform sampler2D tex; uniform vec2 size;"
        "uniform vec4 m; uniform vec3 levels; uniform bool sharpen;"
        "float luma(vec2 pixel){"
        " vec2 p=clamp(pixel,vec2(0.),size-1.);"
        " vec2 uv=vec2(2.*floor(p.x*.5)+1.,size.y-p.y-.5)/size;"
        " vec4 pair=texture2D(tex,uv);"
        " return mix(pair.r,pair.b,mod(p.x,2.));"
        "}"
        "void main(){"
        " vec2 p=floor(gl_FragCoord.xy);"
        " vec2 uv=vec2(2.*floor(p.x*.5)+1.,size.y-p.y-.5)/size;"
        " vec4 pair=texture2D(tex,uv)*255.;"
        " float y=(mix(pair.r,pair.b,mod(p.x,2.))-levels.x)/levels.y;"
        " if(sharpen){"
        "  vec2 dx=vec2(1.,0.),dy=vec2(0.,1.);"
        "  float sum=luma(p+dx)+luma(p-dx)+luma(p+dy)+luma(p-dy);"
        "  float avg=(sum*63.75-levels.x)/levels.y;"
        "  y+=clamp((y-avg)*.65,-.10,.10);"
        " }"
        " vec2 c=(pair.ga-128.)/levels.z;"
        " gl_FragColor=vec4(y+vec3(m.x*c.y,dot(m.yz,c),m.w*c.x),1.);"
        "}";
    GLuint vs = compile(GL_VERTEX_SHADER, vertex);
    GLuint fs = compile(GL_FRAGMENT_SHADER, fragment);
    if (!vs || !fs) return 0;
    v->program = glCreateProgram();
    glAttachShader(v->program, vs);
    glAttachShader(v->program, fs);
    glDeleteShader(vs);
    glDeleteShader(fs);
    glBindAttribLocation(v->program, 0, "pos");
    glLinkProgram(v->program);
    GLint ok;
    glGetProgramiv(v->program, GL_LINK_STATUS, &ok);
    if (!ok) return 0;
    glUseProgram(v->program);
    glUniform2f(glGetUniformLocation(v->program, "size"), v->width, v->height);
    v->sharpen = glGetUniformLocation(v->program, "sharpen");
    v->matrix = glGetUniformLocation(v->program, "m");
    v->levels = glGetUniformLocation(v->program, "levels");
    static const GLfloat vertices[] = {-1,-1, 3,-1, -1,3};
    glVertexAttribPointer(0, 2, GL_FLOAT, GL_FALSE, 0, vertices);
    glEnableVertexAttribArray(0);
    GLuint tex;
    glGenTextures(1, &tex);
    glBindTexture(GL_TEXTURE_2D, tex);
    glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_MIN_FILTER, GL_NEAREST);
    glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_MAG_FILTER, GL_NEAREST);
    glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_WRAP_S, GL_CLAMP_TO_EDGE);
    glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_WRAP_T, GL_CLAMP_TO_EDGE);
    glTexImage2D(GL_TEXTURE_2D, 0, GL_RGBA, v->width/2, v->height, 0,
                 GL_RGBA, GL_UNSIGNED_BYTE, NULL);
    glDisable(GL_DITHER);
    return glGetError() == GL_NO_ERROR;
}

static void render(HubVideo *v, const uint8_t *pixels, const float *matrix, int full, int sharpen) {
    glTexSubImage2D(GL_TEXTURE_2D, 0, 0, 0, v->width/2, v->height,
                    GL_RGBA, GL_UNSIGNED_BYTE, pixels);
    glUniform1i(v->sharpen, sharpen);
    glUniform4fv(v->matrix, 1, matrix);
    glUniform3f(v->levels, full ? 0 : 16, full ? 255 : 219, full ? 255 : 224);
    glDrawArrays(GL_TRIANGLES, 0, 3);
}

void video_close(HubVideo *v) {
    if (!v) return;
    if (v->target) eglDestroySurface(v->display, v->target);
    // All GL objects belong to this private, unshared context.
    if (v->context) eglDestroyContext(v->display, v->context);
    if (v->drawable) wl_egl_window_destroy(v->drawable);
    hub_destroy_proxy(v->viewport);
    if (v->sub) wl_subsurface_destroy(v->sub);
    if (v->surface) wl_surface_destroy(v->surface);
    free(v);
}

HubVideo *video_open(HubWindow *w, int width, int height) {
    struct wl_surface *parent = hub_parent(w);
    if (!parent || !w->sub || !w->viewporter) return NULL;
    struct wl_compositor *compositor = gdk_wayland_display_get_wl_compositor(
        gtk_widget_get_display(w->widget));
    HubVideo *v = calloc(1, sizeof(*v));
    if (!v) return NULL;
    v->window = w;
    v->width = width;
    v->height = height;
    v->surface = wl_compositor_create_surface(compositor);
    if (!v->surface) goto fail;
    // Pointer events must go to the MyGo viewport underneath.
    struct wl_region *empty = wl_compositor_create_region(compositor);
    if (!empty) goto fail;
    wl_surface_set_input_region(v->surface, empty);
    wl_region_destroy(empty);
    v->sub = wl_subcompositor_get_subsurface(w->sub, v->surface, parent);
    if (!v->sub) goto fail;
    wl_subsurface_set_desync(v->sub);
    v->viewport = wl_proxy_marshal_flags(w->viewporter, 1, &viewport_iface, 1, 0,
                                         NULL, v->surface);
    if (!v->viewport) goto fail;
    v->drawable = wl_egl_window_create(v->surface, width, height);
    if (!v->drawable) goto fail;
    v->display = eglGetPlatformDisplay(EGL_PLATFORM_WAYLAND_KHR, w->display, NULL);
    if (!v->display || !eglInitialize(v->display, NULL, NULL)) goto fail;
    EGLint attrs[] = {EGL_SURFACE_TYPE, EGL_WINDOW_BIT, EGL_RENDERABLE_TYPE, EGL_OPENGL_ES2_BIT,
                      EGL_RED_SIZE, 8, EGL_GREEN_SIZE, 8, EGL_BLUE_SIZE, 8, EGL_NONE};
    EGLConfig config;
    EGLint count;
    if (!eglChooseConfig(v->display, attrs, &config, 1, &count) || !count) goto fail;
    struct Binding old = save_binding();
    if (!eglBindAPI(EGL_OPENGL_ES_API)) goto fail;
    EGLint version[] = {EGL_CONTEXT_CLIENT_VERSION, 2, EGL_NONE};
    v->context = eglCreateContext(v->display, config, EGL_NO_CONTEXT, version);
    v->target = eglCreateWindowSurface(v->display, config, (EGLNativeWindowType)v->drawable, NULL);
    int ok = v->context && v->target &&
             eglMakeCurrent(v->display, v->target, v->target, v->context) &&
             eglSwapInterval(v->display, 0) && init_gl(v);
    restore_binding(v, old);
    if (ok) return v;
fail:
    video_close(v);
    return NULL;
}

// Locate the drawing area's origin, including GTK client-side decorations.
static void find_area(GtkWidget *widget, gpointer data) {
    GtkWidget **out = data;
    if (GTK_IS_GL_AREA(widget) || GTK_IS_DRAWING_AREA(widget)) *out = widget;
    else if (GTK_IS_CONTAINER(widget)) gtk_container_foreach(GTK_CONTAINER(widget), find_area, out);
}

int video_draw(HubVideo *v, const uint8_t *pixels, const float *matrix,
               int full, int sharpen, int x, int y, int width, int height) {
    GtkWidget *widget = v->window->widget;
    if (!widget || !gtk_widget_get_mapped(widget)) return 0;
    if (v->dx != x || v->dy != y || v->dw != width || v->dh != height) {
        GtkWidget *area = NULL;
        gint ox, oy;
        find_area(widget, &area);
        if (!area || !gtk_widget_translate_coordinates(area, widget, 0, 0, &ox, &oy))
            return 0;
        wl_subsurface_set_position(v->sub, ox+x, oy+y);
        wl_proxy_marshal_flags(v->viewport, 2, NULL, 1, 0, width, height);
        v->dx = x; v->dy = y; v->dw = width; v->dh = height;
    }
    struct Binding old = save_binding();
    if (!eglBindAPI(EGL_OPENGL_ES_API) ||
        !eglMakeCurrent(v->display, v->target, v->target, v->context)) {
        eglBindAPI(old.api);
        return 0;
    }
    render(v, pixels, matrix, full, sharpen);
    int ok = glGetError() == GL_NO_ERROR && eglSwapBuffers(v->display, v->target);
    restore_binding(v, old);
    return ok;
}
