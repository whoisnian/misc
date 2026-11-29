# misc
A collection of small Go utilities.

## tools
* [**ksplit**](cmd/ksplit): Split Kustomize build output.
* [**term**](cmd/term): A versatile terminal utility.
* [**mockcas**](cmd/mockcas): Mock CAS server and client for testing CAS Protocol 3.0.
* [**cgstats**](cmd/cgstats): Collect and display cgroup statistics of a process or docker containers.
* [**inkako**](cmd/inkako): Convert image and transfer to Nubia Electronic Badge Ink Screen via Bluetooth.
* [**static-fallback**](cmd/static-fallback): Static file server with suffix-based fallback matching.
* [**ds18b20-a103**](cmd/ds18b20-a103): Read temperature from a DS18B20 sensor.
* [**thermocouple-k-a112**](cmd/thermocouple-k-a112): Read temperature from a K-type thermocouple module.
* [**relay-lcus-1**](cmd/relay-lcus-1): Control a single-channel LCUS relay.
* [**usb-hid-keyboard**](cmd/usb-hid-keyboard): USB HID Keyboard emulator with ch9329 or kcom3 serial device.
* [**ch341-oled**](cmd/ch341-oled): Drive an SSD1306 or SH1106 OLED with a CH341 USB to I2C adapter.
* [**bt-hid-relay**](cmd/bt-hid-relay): Share the local keyboard and mouse with another machine as a Bluetooth HID device.
* [**reqdump**](cmd/reqdump): Echo and record HTTP requests as received, with TLS and HTTP/2 client fingerprints.
* [**atv-voice**](cmd/atv-voice): Use a Google voice remote (Chromecast G9N9N) for fcitx5-vinput voice input and mapped buttons.

## build and run
```sh
# build all tools
go build -o ./bin/ ./cmd/...

# build specific tool (e.g., ksplit)
go build -o ./bin/ ./cmd/ksplit

# run specific tool (e.g., ksplit)
./bin/ksplit -help
```
