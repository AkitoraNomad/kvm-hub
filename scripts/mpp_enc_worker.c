/*
 * kvm-mpp-enc: Out-of-process RK3566/Rockchip MPP hardware H.264 / H.265 encoder
 * worker for kvm-node.
 *
 * Reads YUYV 4:2:2 frames from a shared-memory input slot, converts directly
 * into a 16-row-aligned NV12 MppBuffer DMA buffer via ARM64 NEON, encodes with
 * librockchip_mpp, and writes Annex-B NAL packets to the shared-memory output
 * slot. Synchronizes with the Go parent via compact 16-byte binary headers on
 * stdin/stdout.
 *
 * Build on Radxa ROCK 3C (Debian 12 with librockchip-mpp-dev):
 *   gcc -O3 -fopenmp scripts/mpp_enc_worker.c -o /usr/local/bin/kvm-mpp-enc -lrockchip_mpp
 */

#define _GNU_SOURCE
#include <stdio.h>
#include <stdlib.h>
#include <stdint.h>
#include <string.h>
#include <fcntl.h>
#include <unistd.h>
#include <errno.h>
#include <time.h>
#include <sys/mman.h>

#ifdef __aarch64__
#include <arm_neon.h>
#endif

#include <rockchip/rk_mpi.h>
#include <rockchip/mpp_buffer.h>
#include <rockchip/mpp_frame.h>
#include <rockchip/mpp_packet.h>
#include <rockchip/rk_venc_cfg.h>
#include <rockchip/rk_venc_cmd.h>

#define ALIGN16(x) (((x) + 15) & ~15)
#define SHM_MAGIC  0x4B454E43u /* "KENC" */
#define FLAG_FORCE_IDR 1u
#define RESP_KEYFRAME  1u

struct req_hdr {
    uint32_t magic;
    uint32_t stride;
    uint32_t flags;
    uint32_t data_len;
};

struct resp_hdr {
    uint32_t status;
    uint32_t pkt_len;
    uint32_t flags;
    uint32_t encode_us;
};

static inline uint64_t now_us(void) {
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (uint64_t)ts.tv_sec * 1000000ULL + (uint64_t)ts.tv_nsec / 1000ULL;
}

static int read_full(int fd, void *buf, size_t n) {
    uint8_t *p = (uint8_t *)buf;
    size_t got = 0;
    while (got < n) {
        ssize_t r = read(fd, p + got, n - got);
        if (r == 0) return 0;
        if (r < 0) {
            if (errno == EINTR) continue;
            return -1;
        }
        got += (size_t)r;
    }
    return 1;
}

static int write_full(int fd, const void *buf, size_t n) {
    const uint8_t *p = (const uint8_t *)buf;
    size_t sent = 0;
    while (sent < n) {
        ssize_t w = write(fd, p + sent, n - sent);
        if (w < 0) {
            if (errno == EINTR) continue;
            return -1;
        }
        sent += (size_t)w;
    }
    return 0;
}

static void yuyv_to_nv12(const uint8_t *src, uint8_t *dst_y, uint8_t *dst_uv,
                         int w, int h, int src_stride, int y_stride, int uv_stride) {
    #pragma omp parallel for schedule(static)
    for (int y = 0; y < h; y += 2) {
        const uint8_t *s0 = src + (size_t)y * src_stride;
        const uint8_t *s1 = s0 + src_stride;
        uint8_t *dy0 = dst_y + (size_t)y * y_stride;
        uint8_t *dy1 = dy0 + y_stride;
        uint8_t *duv = dst_uv + (size_t)(y >> 1) * uv_stride;
        int x = 0;
#ifdef __aarch64__
        for (; x + 16 <= w; x += 16) {
            uint8x16x2_t p0 = vld2q_u8(s0 + (x << 1));
            uint8x16x2_t p1 = vld2q_u8(s1 + (x << 1));
            vst1q_u8(dy0 + x, p0.val[0]);
            vst1q_u8(dy1 + x, p1.val[0]);
            vst1q_u8(duv + x, vrhaddq_u8(p0.val[1], p1.val[1]));
        }
#endif
        for (; x < w; x += 2) {
            dy0[x]     = s0[2 * x];
            dy0[x + 1] = s0[2 * x + 2];
            dy1[x]     = s1[2 * x];
            dy1[x + 1] = s1[2 * x + 2];
            duv[x]     = (uint8_t)(((unsigned)s0[2 * x + 1] + (unsigned)s1[2 * x + 1] + 1) >> 1);
            duv[x + 1] = (uint8_t)(((unsigned)s0[2 * x + 3] + (unsigned)s1[2 * x + 3] + 1) >> 1);
        }
    }
}

static int is_keyframe_nal(const uint8_t *buf, size_t len, int is_h265) {
    for (size_t i = 0; i + 4 < len; i++) {
        size_t start = 0;
        if (buf[i] == 0 && buf[i+1] == 0 && buf[i+2] == 1) {
            start = i + 3;
        } else if (buf[i] == 0 && buf[i+1] == 0 && buf[i+2] == 0 && buf[i+3] == 1) {
            start = i + 4;
        } else {
            continue;
        }
        if (start >= len) break;
        if (is_h265) {
            uint8_t nalu = (buf[start] >> 1) & 0x3F;
            if (nalu == 19 || nalu == 20 || nalu == 32) return 1; /* IDR_W_RADL / IDR_N_LP / VPS */
        } else {
            uint8_t nalu = buf[start] & 0x1F;
            if (nalu == 5 || nalu == 7) return 1; /* IDR / SPS */
        }
    }
    return 0;
}

int main(int argc, char **argv) {
    const char *shm_path = NULL;
    const char *codec_name = "h264";
    size_t in_cap = 0, out_cap = 0;
    int w = 1920, h = 1080, fps = 30, bps = 6000000, gop = 60;

    for (int i = 1; i < argc; i++) {
        if (!strcmp(argv[i], "-shm") && i + 1 < argc) shm_path = argv[++i];
        else if (!strcmp(argv[i], "-in-cap") && i + 1 < argc) in_cap = (size_t)atoll(argv[++i]);
        else if (!strcmp(argv[i], "-out-cap") && i + 1 < argc) out_cap = (size_t)atoll(argv[++i]);
        else if (!strcmp(argv[i], "-codec") && i + 1 < argc) codec_name = argv[++i];
        else if (!strcmp(argv[i], "-w") && i + 1 < argc) w = atoi(argv[++i]);
        else if (!strcmp(argv[i], "-h") && i + 1 < argc) h = atoi(argv[++i]);
        else if (!strcmp(argv[i], "-fps") && i + 1 < argc) fps = atoi(argv[++i]);
        else if (!strcmp(argv[i], "-bps") && i + 1 < argc) bps = atoi(argv[++i]);
        else if (!strcmp(argv[i], "-gop") && i + 1 < argc) gop = atoi(argv[++i]);
    }
    if (!shm_path || in_cap == 0 || out_cap == 0) {
        fprintf(stderr, "mpp_enc_worker: missing -shm/-in-cap/-out-cap\n");
        return 2;
    }

    int is_h265 = !strcmp(codec_name, "h265") || !strcmp(codec_name, "hevc");
    MppCodingType coding = is_h265 ? MPP_VIDEO_CodingHEVC : MPP_VIDEO_CodingAVC;

    int shm_fd = open(shm_path, O_RDWR);
    if (shm_fd < 0) {
        perror("open shm");
        return 1;
    }
    uint8_t *shm = mmap(NULL, in_cap + out_cap, PROT_READ | PROT_WRITE, MAP_SHARED, shm_fd, 0);
    close(shm_fd);
    if (shm == MAP_FAILED) {
        perror("mmap shm");
        return 1;
    }

    MppCtx ctx = NULL;
    MppApi *mpi = NULL;
    if (mpp_create(&ctx, &mpi) != MPP_OK) {
        fprintf(stderr, "mpp_create failed\n");
        return 1;
    }
    MppPollType timeout = MPP_POLL_BLOCK;
    mpi->control(ctx, MPP_SET_OUTPUT_TIMEOUT, &timeout);
    if (mpp_init(ctx, MPP_CTX_ENC, coding) != MPP_OK) {
        fprintf(stderr, "mpp_init(%s) failed\n", codec_name);
        return 1;
    }

    int hor_stride = ALIGN16(w);
    int ver_stride = ALIGN16(h);
    size_t frame_size = (size_t)hor_stride * ver_stride * 3 / 2;

    MppEncCfg cfg = NULL;
    mpp_enc_cfg_init(&cfg);
    mpi->control(ctx, MPP_ENC_GET_CFG, cfg);

    mpp_enc_cfg_set_s32(cfg, "prep:width", w);
    mpp_enc_cfg_set_s32(cfg, "prep:height", h);
    mpp_enc_cfg_set_s32(cfg, "prep:hor_stride", hor_stride);
    mpp_enc_cfg_set_s32(cfg, "prep:ver_stride", ver_stride);
    mpp_enc_cfg_set_s32(cfg, "prep:format", MPP_FMT_YUV420SP);

    mpp_enc_cfg_set_s32(cfg, "rc:mode", MPP_ENC_RC_MODE_VBR);
    mpp_enc_cfg_set_s32(cfg, "rc:bps_target", bps);
    mpp_enc_cfg_set_s32(cfg, "rc:bps_max", bps);
    mpp_enc_cfg_set_s32(cfg, "rc:bps_min", bps / 20 > 100000 ? bps / 20 : 100000);
    mpp_enc_cfg_set_s32(cfg, "rc:fps_in_flex", 0);
    mpp_enc_cfg_set_s32(cfg, "rc:fps_in_num", fps);
    mpp_enc_cfg_set_s32(cfg, "rc:fps_in_denorm", 1);
    mpp_enc_cfg_set_s32(cfg, "rc:fps_out_flex", 0);
    mpp_enc_cfg_set_s32(cfg, "rc:fps_out_num", fps);
    mpp_enc_cfg_set_s32(cfg, "rc:fps_out_denorm", 1);
    mpp_enc_cfg_set_s32(cfg, "rc:gop", gop);
    mpp_enc_cfg_set_s32(cfg, "rc:max_reenc_times", 0);
    /* Prevent oversized IDR micro-bursts over Wi-Fi while keeping text sharp */
    mpp_enc_cfg_set_s32(cfg, "rc:qp_init", 26);
    mpp_enc_cfg_set_s32(cfg, "rc:qp_min", 22);
    mpp_enc_cfg_set_s32(cfg, "rc:qp_max", 42);
    mpp_enc_cfg_set_s32(cfg, "rc:qp_min_i", 26);
    mpp_enc_cfg_set_s32(cfg, "rc:qp_max_i", 40);
    mpp_enc_cfg_set_s32(cfg, "rc:qp_delta_ip", 2);
    mpp_enc_cfg_set_s32(cfg, "rc:max_i_prop", 20);
    mpp_enc_cfg_set_s32(cfg, "rc:min_i_prop", 8);

    mpp_enc_cfg_set_s32(cfg, "codec:type", coding);
    if (is_h265) {
        mpp_enc_cfg_set_s32(cfg, "h265:profile", 1);
        mpp_enc_cfg_set_s32(cfg, "h265:qp_init", 26);
    } else {
        /* Main Profile + CABAC: ~20% lower bitrate than Baseline CAVLC, universal in browsers */
        mpp_enc_cfg_set_s32(cfg, "h264:profile", 77);
        mpp_enc_cfg_set_s32(cfg, "h264:level", 41);
        mpp_enc_cfg_set_s32(cfg, "h264:cabac_en", 1);
        mpp_enc_cfg_set_s32(cfg, "h264:cabac_idc", 0);
        mpp_enc_cfg_set_s32(cfg, "h264:qp_init", 26);
    }

    if (mpi->control(ctx, MPP_ENC_SET_CFG, cfg) != MPP_OK) {
        fprintf(stderr, "MPP_ENC_SET_CFG failed\n");
        return 1;
    }
    MppEncHeaderMode hmode = MPP_ENC_HEADER_MODE_EACH_IDR;
    mpi->control(ctx, MPP_ENC_SET_HEADER_MODE, &hmode);
    MppEncSeiMode sei_mode = MPP_ENC_SEI_MODE_DISABLE;
    mpi->control(ctx, MPP_ENC_SET_SEI_CFG, &sei_mode);

    MppBufferGroup grp = NULL;
    mpp_buffer_group_get_internal(&grp, MPP_BUFFER_TYPE_DRM | MPP_BUFFER_FLAGS_CACHABLE);
    MppBuffer frm_buf = NULL;
    if (mpp_buffer_get(grp, &frm_buf, frame_size) != MPP_OK) {
        fprintf(stderr, "mpp_buffer_get failed\n");
        return 1;
    }
    uint8_t *dma_ptr = (uint8_t *)mpp_buffer_get_ptr(frm_buf);

    /* Signal readiness to Go parent */
    if (write_full(STDOUT_FILENO, "RDY\n", 4) != 0) {
        return 1;
    }

    uint8_t *in_slot = shm;
    uint8_t *out_slot = shm + in_cap;

    struct req_hdr req;
    for (;;) {
        int r = read_full(STDIN_FILENO, &req, sizeof(req));
        if (r <= 0) break;

        struct resp_hdr resp = {0};
        if (req.magic != SHM_MAGIC || req.data_len > in_cap || req.stride < (uint32_t)(w * 2)) {
            resp.status = 1;
            if (write_full(STDOUT_FILENO, &resp, sizeof(resp)) != 0) break;
            continue;
        }

        uint64_t t0 = now_us();
        yuyv_to_nv12(in_slot, dma_ptr, dma_ptr + (size_t)hor_stride * ver_stride,
                     w, h, (int)req.stride, hor_stride, hor_stride);
        mpp_buffer_sync_end(frm_buf);

        if (req.flags & FLAG_FORCE_IDR) {
            mpi->control(ctx, MPP_ENC_SET_IDR_FRAME, NULL);
        }

        MppFrame frame = NULL;
        mpp_frame_init(&frame);
        mpp_frame_set_width(frame, w);
        mpp_frame_set_height(frame, h);
        mpp_frame_set_hor_stride(frame, hor_stride);
        mpp_frame_set_ver_stride(frame, ver_stride);
        mpp_frame_set_fmt(frame, MPP_FMT_YUV420SP);
        mpp_frame_set_buffer(frame, frm_buf);

        MppPacket pkt = NULL;
        MPP_RET ret = mpi->encode_put_frame(ctx, frame);
        if (ret == MPP_OK) {
            ret = mpi->encode_get_packet(ctx, &pkt);
        }
        uint64_t t1 = now_us();

        if (ret != MPP_OK || !pkt) {
            resp.status = 2;
        } else {
            const uint8_t *pptr = (const uint8_t *)mpp_packet_get_pos(pkt);
            size_t plen = mpp_packet_get_length(pkt);
            if (plen > out_cap) {
                resp.status = 3;
            } else {
                memcpy(out_slot, pptr, plen);
                resp.status = 0;
                resp.pkt_len = (uint32_t)plen;
                resp.encode_us = (uint32_t)(t1 - t0);
                if (is_keyframe_nal(pptr, plen, is_h265)) {
                    resp.flags |= RESP_KEYFRAME;
                }
            }
            mpp_packet_deinit(&pkt);
        }
        mpp_frame_deinit(&frame);

        if (write_full(STDOUT_FILENO, &resp, sizeof(resp)) != 0) break;
    }

    mpp_buffer_put(frm_buf);
    mpp_buffer_group_put(grp);
    mpp_enc_cfg_deinit(cfg);
    mpp_destroy(ctx);
    munmap(shm, in_cap + out_cap);
    return 0;
}
