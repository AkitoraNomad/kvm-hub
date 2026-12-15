#include "radio.h"
#include <stdatomic.h>
#include <stdio.h>
#include <string.h>
#include "freertos/FreeRTOS.h"
#include "freertos/queue.h"
#include "esp_random.h"
#include "esp_timer.h"
#include "nvs_flash.h"
#include "nimble/nimble_port.h"
#include "nimble/nimble_port_freertos.h"
#include "host/ble_hs.h"
#include "host/util/util.h"
#include "services/gap/ble_svc_gap.h"
#include "services/gatt/ble_svc_gatt.h"

// A complete command fits in one authenticated ATT write. A reply always
// echoes the eight-byte header, even on protocol errors.
#define UUID(n) BLE_UUID128_INIT(0x17,0xe6,0xcf,0x35,0x5e,0x92,0xd8,0x9c,0x28,0x4b,0xc5,0xf2,n,0x10,0x2b,0xe1)
static const ble_uuid128_t service_id = UUID(0), command_id = UUID(1);
static uint16_t value_handle;
static uint8_t addr_type;
static char address[18];
static nvs_handle_t settings;
static atomic_bool ready, enabled, subscribed;
static atomic_uint link = BLE_HS_CONN_HANDLE_NONE, generation, pair_until;
static atomic_int passkey = -1;
static QueueHandle_t requests;

typedef struct {
    uint32_t generation, session, sequence;
    char line[LINE_LIMIT + 1];
} request_t;

void ble_store_config_init(void);

static uint32_t seconds(void) { return esp_timer_get_time() / 1000000; }
static bool pairing(void) { return enabled && seconds() < pair_until; }
bool radio_connected(void) { return link != BLE_HS_CONN_HANDLE_NONE; }

static bool bonded(void)
{
    ble_addr_t peer;
    int count = 0;
    return !ble_store_util_bonded_peers(&peer, &count, 1) && count == 1;
}

static bool authorized(uint16_t handle)
{
    struct ble_gap_conn_desc d;
    return ready && enabled && link == handle && subscribed &&
        !ble_gap_conn_find(handle, &d) && d.sec_state.encrypted &&
        d.sec_state.authenticated && d.sec_state.bonded && d.sec_state.key_size == 16;
}

static int write_command(uint16_t handle, uint16_t attr, struct ble_gatt_access_ctxt *ctx, void *arg)
{
    if (ctx->op != BLE_GATT_ACCESS_OP_WRITE_CHR) return BLE_ATT_ERR_WRITE_NOT_PERMITTED;
    request_t msg = {.generation = generation};
    if (!authorized(handle)) return BLE_ATT_ERR_INSUFFICIENT_AUTHEN;
    uint16_t len = OS_MBUF_PKTLEN(ctx->om);
    if (len <= HEADER_LEN || len > LINE_LIMIT + HEADER_LEN ||
        ble_att_mtu(handle) < HEADER_LEN + REPLY_LIMIT + 3) return BLE_ATT_ERR_INVALID_ATTR_VALUE_LEN;
    if (os_mbuf_copydata(ctx->om, 0, 4, &msg.session) ||
        os_mbuf_copydata(ctx->om, 4, 4, &msg.sequence) ||
        os_mbuf_copydata(ctx->om, HEADER_LEN, len - HEADER_LEN, msg.line)) return BLE_ATT_ERR_UNLIKELY;
    for (int i = 0; i < len - HEADER_LEN; ++i) {
        char c = msg.line[i];
        if ((c < 32 && c != '\t') || c > 126) return BLE_ATT_ERR_INVALID_ATTR_VALUE_LEN;
    }
    return xQueueSend(requests, &msg, 0) == pdTRUE ? 0 : BLE_ATT_ERR_INSUFFICIENT_RES;
}

static const struct ble_gatt_svc_def services[] = {
    {.type = BLE_GATT_SVC_TYPE_PRIMARY, .uuid = &service_id.u,
     .characteristics = (struct ble_gatt_chr_def[]){
        {.uuid = &command_id.u, .val_handle = &value_handle, .access_cb = write_command,
         .flags = BLE_GATT_CHR_F_WRITE | BLE_GATT_CHR_F_WRITE_ENC |
                  BLE_GATT_CHR_F_WRITE_AUTHEN | BLE_GATT_CHR_F_NOTIFY},
        {0}}},
    {0}
};

static void invalidate(void)
{
    subscribed = false;
    passkey = -1;
    atomic_fetch_add(&generation, 1);
}

static void disconnect_peer(void)
{
    invalidate();
    uint16_t handle = link;
    if (handle != BLE_HS_CONN_HANDLE_NONE)
        ble_gap_terminate(handle, BLE_ERR_REM_USER_CONN_TERM);
}

static int gap_event(struct ble_gap_event *ev, void *arg)
{
    switch (ev->type) {
    case BLE_GAP_EVENT_CONNECT:
        if (!ev->connect.status) {
            invalidate();
            link = ev->connect.conn_handle;
            if (!enabled || (!pairing() && !bonded())) disconnect_peer();
            else if (bonded()) ble_gap_security_initiate(ev->connect.conn_handle);
        }
        break;
    case BLE_GAP_EVENT_DISCONNECT:
        invalidate();
        link = BLE_HS_CONN_HANDLE_NONE;
        break;
    case BLE_GAP_EVENT_SUBSCRIBE:
        if (ev->subscribe.attr_handle == value_handle) {
            if (!ev->subscribe.cur_notify) invalidate();
            else subscribed = true;
        }
        break;
    case BLE_GAP_EVENT_REPEAT_PAIRING:
        // Never replace the existing binding because of a wireless request.
        disconnect_peer();
        return BLE_GAP_REPEAT_PAIRING_IGNORE;
    case BLE_GAP_EVENT_PASSKEY_ACTION: {
        if (!pairing() || bonded() || ev->passkey.params.action != BLE_SM_IOACT_DISP) {
            disconnect_peer();
            break;
        }
        struct ble_sm_io io = {.action = BLE_SM_IOACT_DISP, .passkey = esp_random() % 1000000};
        passkey = io.passkey;
        if (ble_sm_inject_io(ev->passkey.conn_handle, &io)) disconnect_peer();
        break;
    }
    case BLE_GAP_EVENT_ENC_CHANGE:
        passkey = -1;
        if (ev->enc_change.status) disconnect_peer();
        break;
    }
    return 0;
}

static void on_reset(int reason)
{
    ready = false;
    invalidate();
    link = BLE_HS_CONN_HANDLE_NONE;
}

static void on_sync(void)
{
    uint8_t a[6];
    if (ble_hs_util_ensure_addr(0) || ble_hs_id_infer_auto(0, &addr_type) ||
        ble_hs_id_copy_addr(addr_type, a, NULL)) return;
    snprintf(address, sizeof address, "%02X:%02X:%02X:%02X:%02X:%02X",
             a[5], a[4], a[3], a[2], a[1], a[0]);
    ready = true;
}

static void host(void *arg)
{
    nimble_port_run();
    nimble_port_freertos_deinit();
}

// No automatic NVS erase on failure. UART remains usable with BLE disabled.
void radio_init(void)
{
    if (nvs_flash_init() != ESP_OK || nvs_open("kvm", NVS_READWRITE, &settings) != ESP_OK) return;
    uint8_t on = 0;
    if (!nvs_get_u8(settings, "enabled", &on)) enabled = on != 0;
    requests = xQueueCreate(1, sizeof(request_t));
    if (!requests || nimble_port_init() != ESP_OK) return;
    ble_hs_cfg.reset_cb = on_reset;
    ble_hs_cfg.sync_cb = on_sync;
    ble_hs_cfg.sm_io_cap = BLE_HS_IO_DISPLAY_ONLY;
    ble_hs_cfg.sm_bonding = 1;
    ble_hs_cfg.sm_mitm = 1;
    ble_hs_cfg.sm_sc = 1;
    ble_hs_cfg.sm_our_key_dist = BLE_SM_PAIR_KEY_DIST_ENC | BLE_SM_PAIR_KEY_DIST_ID;
    ble_hs_cfg.sm_their_key_dist = BLE_SM_PAIR_KEY_DIST_ENC | BLE_SM_PAIR_KEY_DIST_ID;
    ble_svc_gap_init();
    ble_svc_gatt_init();
    if (ble_gatts_count_cfg(services) || ble_gatts_add_svcs(services) ||
        ble_svc_gap_device_name_set("KVM-S3")) return;
    ble_store_config_init();
    nimble_port_freertos_init(host);
}

static void advertise(void)
{
    if (radio_connected() || ble_gap_adv_active()) return;
    struct ble_hs_adv_fields fields = {
        .flags = BLE_HS_ADV_F_DISC_GEN | BLE_HS_ADV_F_BREDR_UNSUP,
        .name = (uint8_t *)"KVM-S3", .name_len = 6, .name_is_complete = 1,
        .uuids128 = &service_id, .num_uuids128 = 1, .uuids128_is_complete = 1,
    };
    struct ble_gap_adv_params params = {
        .conn_mode = BLE_GAP_CONN_MODE_UND, .disc_mode = BLE_GAP_DISC_MODE_GEN,
    };
    if (!ble_gap_adv_set_fields(&fields))
        ble_gap_adv_start(addr_type, NULL, BLE_HS_FOREVER, &params, gap_event, NULL);
}

static bool set_enabled(bool on)
{
    if (nvs_set_u8(settings, "enabled", on) || nvs_commit(settings)) return false;
    enabled = on;
    if (!on) {
        pair_until = 0;
        ble_gap_adv_stop();
        disconnect_peer();
    }
    return true;
}

// Administrative commands are reachable exclusively through wired UART.
void radio_manage(const char *line, char *reply)
{
    const char *msg = "OK";
    if (!ready) msg = "ERR BT";
    else if (!strcmp(line, "BT STATUS")) {
        snprintf(reply, REPLY_LIMIT, "OK ADDR=%s ON=%d BONDED=%d PAIR=%d LINK=%d",
                 address, (int)enabled, bonded(), pairing(), radio_connected());
        return;
    } else if (!strcmp(line, "BT PAIR 60")) {
        if (bonded() || radio_connected()) msg = "ERR BUSY";
        else if (!set_enabled(true)) msg = "ERR NVS";
        else {
            pair_until = seconds() + 60;
            snprintf(reply, REPLY_LIMIT, "OK ADDR=%s", address);
            return;
        }
    } else if (!strcmp(line, "BT PASSKEY")) {
        int code = passkey;
        if (pairing() && code >= 0) {
            snprintf(reply, REPLY_LIMIT, "OK PASSKEY=%06d", code);
            return;
        }
        msg = "ERR WAIT";
    } else if (!strcmp(line, "BT CANCEL")) {
        pair_until = 0;
        passkey = -1;
        if (!bonded()) { ble_gap_adv_stop(); disconnect_peer(); }
    } else if (!strcmp(line, "BT DISCONNECT")) disconnect_peer();
    else if (!strcmp(line, "BT FORGET")) {
        if (radio_connected()) msg = "ERR BUSY";
        else if (!set_enabled(false) || ble_store_clear()) msg = "ERR NVS";
    } else if (!strcmp(line, "BT ON") || !strcmp(line, "BT OFF")) {
        if (!set_enabled(!strcmp(line, "BT ON"))) msg = "ERR NVS";
    } else msg = "ERR SYNTAX";
    strcpy(reply, msg);
}

void radio_poll(route_t *r, bridge_t *b, bool online, int64_t now)
{
    static int64_t next_check;
    route_tick(r, b, generation, online, now);
    if (!ready) return;
    if (enabled && now >= next_check) {
        next_check = now + 200;
        bool known = (pair_until || (!radio_connected() && !ble_gap_adv_active())) && bonded();
        if (pair_until && (known || !pairing())) {
            pair_until = 0;
            passkey = -1;
            if (!known) { ble_gap_adv_stop(); disconnect_peer(); }
        }
        if (known || pairing()) advertise();
    }
    request_t msg;
    if (xQueueReceive(requests, &msg, 0) != pdTRUE) return;
    uint16_t handle = link;
    if (msg.generation != generation || !authorized(handle)) return;
    uint8_t packet[HEADER_LEN + REPLY_LIMIT];
    memcpy(packet, &msg.session, 4);
    memcpy(packet + 4, &msg.sequence, 4);
    char *reply = (char *)packet + HEADER_LEN;
    route_ble(r, b, msg.generation, msg.session, msg.sequence, msg.line, online, now, reply);
    if (msg.generation != generation || !authorized(handle)) return;
    struct os_mbuf *om = ble_hs_mbuf_from_flat(packet, HEADER_LEN + strlen(reply));
    if (!om || ble_gatts_notify_custom(handle, value_handle, om)) disconnect_peer();
}
