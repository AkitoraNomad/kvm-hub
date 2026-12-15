idf_component_register(SRCS "main.c" "protocol.c" "radio.c" "route.c" INCLUDE_DIRS "."
                       PRIV_REQUIRES esp_driver_uart esp_timer esp_hw_support bt nvs_flash)
