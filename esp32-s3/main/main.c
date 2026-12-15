#include <stdatomic.h>
#include <stdio.h>
#include <string.h>
#include "freertos/FreeRTOS.h"
#include "freertos/task.h"
#include "driver/uart.h"
#include "esp_mac.h"
#include "esp_timer.h"
#include "tinyusb.h"
#include "tinyusb_default_config.h"
#include "class/hid/hid_device.h"
#include "protocol.h"
#include "radio.h"

#define PORT UART_NUM_0
#define USB_TIMEOUT_MS 100

static TaskHandle_t worker;
static atomic_bool detached;
static char serial[13];
static const char *strings[] = {
    (const char[]){0x09,0x04}, "ESP32-S3", "S3 Keyboard + Absolute Mouse",
    serial, "Keyboard and Absolute Pointer"
};

static const uint8_t reports[] = {
    TUD_HID_REPORT_DESC_KEYBOARD(HID_REPORT_ID(KEYBOARD)),
    TUD_HID_REPORT_DESC_ABSMOUSE(HID_REPORT_ID(POINTER))
};
static const uint8_t config[] = {
    TUD_CONFIG_DESCRIPTOR(1, 1, 0, TUD_CONFIG_DESC_LEN + TUD_HID_DESC_LEN, 0, 100),
    TUD_HID_DESCRIPTOR(0, 4, HID_ITF_PROTOCOL_NONE, sizeof reports, 0x81, 16, 1)
};

const uint8_t *tud_hid_descriptor_report_cb(uint8_t instance) { return reports; }

uint16_t tud_hid_get_report_cb(uint8_t instance, uint8_t id, hid_report_type_t type,
                               uint8_t *buf, uint16_t len)
{
    // No unsolicited pointer position, including at USB enumeration.
    return 0;
}

void tud_hid_set_report_cb(uint8_t instance, uint8_t id, hid_report_type_t type,
                            const uint8_t *buf, uint16_t len)
{
    // Keyboard LED output is ignored.
}

void tud_hid_report_complete_cb(uint8_t instance, const uint8_t *data, uint16_t len)
{
    xTaskNotify(worker, 1, eSetValueWithOverwrite);
}

void tud_hid_report_failed_cb(uint8_t instance, hid_report_type_t type,
                               const uint8_t *data, uint16_t len)
{
    if (type == HID_REPORT_TYPE_INPUT) xTaskNotify(worker, 2, eSetValueWithOverwrite);
}

static void on_usb(tinyusb_event_t *event, void *arg)
{
    if (event->id == TINYUSB_EVENT_DETACHED) {
        atomic_store(&detached, true);
        xTaskNotify(worker, 2, eSetValueWithOverwrite);
    }
}

static int64_t millis(void) { return esp_timer_get_time() / 1000; }

// Only the shared USB worker sends reports. Wait for the host to accept a press before
// submitting its release. Never retry a tap if delivery is uncertain.
static bool transmit(device_t dev, const input_t *s, int wheel, int pan)
{
    if (!tud_hid_ready() || atomic_load(&detached)) return false;
    uint32_t result;
    xTaskNotifyWait(0, UINT32_MAX, &result, 0);
    bool sent = dev == KEYBOARD ?
        tud_hid_keyboard_report(KEYBOARD, s->mods, s->keys) :
        tud_hid_abs_mouse_report(POINTER, s->buttons, s->x, s->y, wheel, pan);
    return sent && xTaskNotifyWait(0, UINT32_MAX, &result, pdMS_TO_TICKS(USB_TIMEOUT_MS))
           && result == 1;
}

static void start_usb(void)
{
    uint8_t mac[6];
    ESP_ERROR_CHECK(esp_efuse_mac_get_default(mac));
    for (int i = 0; i < 6; i++) snprintf(serial + i*2, 3, "%02X", mac[i]);
    tinyusb_config_t cfg = TINYUSB_DEFAULT_CONFIG();
    cfg.descriptor.full_speed_config = config;
    cfg.descriptor.string = strings;
    cfg.descriptor.string_count = sizeof strings / sizeof strings[0];
    cfg.event_cb = on_usb;
    ESP_ERROR_CHECK(tinyusb_driver_install(&cfg));
}

static void start_uart(void)
{
    const uart_config_t cfg = {
        .baud_rate = 115200, .data_bits = UART_DATA_8_BITS,
        .parity = UART_PARITY_DISABLE, .stop_bits = UART_STOP_BITS_1,
        .flow_ctrl = UART_HW_FLOWCTRL_DISABLE, .source_clk = UART_SCLK_DEFAULT
    };
    ESP_ERROR_CHECK(uart_driver_install(PORT, 4096, 0, 0, NULL, 0));
    ESP_ERROR_CHECK(uart_param_config(PORT, &cfg));
    ESP_ERROR_CHECK(uart_set_pin(PORT, 43, 44, UART_PIN_NO_CHANGE, UART_PIN_NO_CHANGE));
    ESP_ERROR_CHECK(uart_set_rx_timeout(PORT, 2));
    ESP_ERROR_CHECK(uart_flush_input(PORT));
}

void app_main(void)
{
    worker = xTaskGetCurrentTaskHandle();
    start_uart();
    start_usb();
    radio_init();
    route_t route = {0};
    bridge_t bridge = {.send = transmit};
    char line[LINE_LIMIT+1], reply[REPLY_LIMIT];
    size_t used = 0;
    bool invalid = false;
    int64_t last = 0;
    for (;;) {
        uint8_t c;
        int count = uart_read_bytes(PORT, &c, 1, pdMS_TO_TICKS(radio_connected() ? 2 : 10));
        int64_t now = millis();
        if (atomic_exchange(&detached, false)) service(&bridge, false, now);
        bool online = tud_ready();
        radio_poll(&route, &bridge, online, now);
        // Discard a stale/incomplete frame through its next delimiter.
        if (used && now - last > 500) invalid = true;
        if (count != 1) continue;
        last = now;
        if (c == '\n' || c == '\r') {
            if (!used && !invalid) continue;
            line[used] = 0;
            if (invalid) strcpy(reply, "ERR FRAME");
            else if (!strncmp(line, "BT ", 3)) radio_manage(line, reply);
            else route_uart(&route, &bridge, line, online, now, reply);
            uart_write_bytes(PORT, reply, strlen(reply));
            uart_write_bytes(PORT, "\n", 1);
            used = 0;
            invalid = false;
        } else if (used == LINE_LIMIT || (c < 32 && c != '\t') || c > 126) {
            invalid = true;
        } else if (!invalid) {
            line[used++] = c;
        }
    }
}
