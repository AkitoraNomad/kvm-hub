// Exercise the same GLES2 program as the Wayland video surface, with a
// synthetic 256x16 pbuffer. No desktop capture or display server required.
#include "../video_linux.c"
#include <math.h>
#include <stdio.h>

#define W 256
#define H 16
static uint8_t frame[W * H * 2], rgba[W * H * 4];

int main(void) {
    EGLDisplay display = eglGetPlatformDisplay(EGL_PLATFORM_SURFACELESS_MESA, NULL, NULL);
    EGLint attrs[] = {EGL_SURFACE_TYPE, EGL_PBUFFER_BIT, EGL_RENDERABLE_TYPE, EGL_OPENGL_ES2_BIT,
                      EGL_RED_SIZE, 8, EGL_GREEN_SIZE, 8, EGL_BLUE_SIZE, 8, EGL_NONE};
    EGLConfig config;
    EGLint count;
    if (!eglInitialize(display, NULL, NULL) ||
        !eglChooseConfig(display, attrs, &config, 1, &count) || count != 1) return 2;
    EGLint size[] = {EGL_WIDTH, W, EGL_HEIGHT, H, EGL_NONE};
    EGLint version[] = {EGL_CONTEXT_CLIENT_VERSION, 2, EGL_NONE};
    EGLSurface surface = eglCreatePbufferSurface(display, config, size);
    EGLContext context = eglCreateContext(display, config, EGL_NO_CONTEXT, version);
    HubVideo v = {.width=W, .height=H};
    if (!eglMakeCurrent(display, surface, surface, context) || !init_gl(&v)) return 2;
    for (int k=0; k<sizeof(frame); ++k) frame[k] = k*7 + k/4 + k/(W*2);
    float matrices[][4] = {{1.402, -0.344136, -0.714136, 1.772},
                           {1.5748, -0.187324, -0.468124, 1.8556}};
    int worst = 0;
    for (int n=0; n<4; n++) {
        int full = n%2;
        const float *m = matrices[n/2];
        render(&v, frame, m, full);
        glReadPixels(0, 0, W, H, GL_RGBA, GL_UNSIGNED_BYTE, rgba);
        if (glGetError() != GL_NO_ERROR) return 2;
        for (int y=0; y<H; y++) for (int x=0; x<W; x++) {
            int i = 2*(y*W+x);
            float l = full ? frame[i] : (frame[i]-16)*255.f/219;
            float u = (frame[(i&~3)+1]-128)*(full ? 1.f : 255.f/224);
            float c = (frame[(i&~3)+3]-128)*(full ? 1.f : 255.f/224);
            float ref[] = {l+m[0]*c, l+m[1]*u+m[2]*c, l+m[3]*u, 255};
            for (int k=0; k<4; k++) {
                int expected = roundf(fminf(255, fmaxf(0, ref[k])));
                int error = abs(expected-rgba[4*((H-1-y)*W+x)+k]);
                if (error>worst) worst = error;
            }
        }
    }
    eglMakeCurrent(display, EGL_NO_SURFACE, EGL_NO_SURFACE, EGL_NO_CONTEXT);
    eglDestroyContext(display, context);
    eglDestroySurface(display, surface);
    eglTerminate(display);
    printf("4 YUYV conversions, max channel error %d\n",worst);
    return worst > 2;
}
