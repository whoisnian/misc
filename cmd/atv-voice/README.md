# atv-voice
Use the microphone of a Google voice remote (Chromecast G9N9N and compatibles) for voice input with
[fcitx5-vinput](https://github.com/xifan2333/fcitx5-vinput): hold the voice key to talk, or tap it once
for hands-free and press it again to stop. The text is entered into the focused window by vinput.
The other buttons are mapped to keys or commands.

The remote pairs as an ordinary Bluetooth LE HID device, but its voice goes through the vendor
*Android TV Voice over BLE* (ATVV) GATT service, which neither BlueZ nor PipeWire understands, so it never
shows up as a microphone. This tool runs in the desktop session as a normal user (no root, nothing under
`/etc` touched) and bridges the two.

## how it works
```
 remote voice key ──▶ ATVV control  (ab5e0004, notify)   AUDIO_START / AUDIO_STOP
                      ATVV audio    (ab5e0003, notify)   16 kHz IMA ADPCM, 128-byte packets
                      ATVV commands (ab5e0002, write)    GET_CAPS / MIC_OPEN / MIC_CLOSE
                             │  BlueZ GATT over the system D-Bus
                             ▼
                  ADPCM decode → DC blocker + gain
                             │
                             ▼
     FIFO ──▶ pipewire-pulse module-pipe-source "atv_remote_mic" (16 kHz mono virtual microphone)
                             │
                             ▼
     fcitx5-vinput: StartRecording / StopRecording over the session D-Bus → ASR → text committed
```

* For each utterance vinput's capture device is switched to the virtual microphone and restored afterwards
  (`vinput device use`), so the keyboard trigger (`Alt_R`) keeps using the usual microphone.
* `module-pipe-source` adapts to the slightly irregular packet timing, so PCM is written as it arrives with
  no extra buffering or resampling.
* The virtual microphone is loaded at start and unloaded at exit; a source or capture device setting left
  behind by a run that did not exit cleanly is cleaned up on the next start.
* Recognized text is logged; the vinput scene for post-processing can be picked with `-scene`.
* The tool waits for the remote when it is not connected, and picks it up again after reconnects.

## buttons
On Linux the buttons arrive as consumer-control keys, but udev tags the remote's keyboard as a tablet pad
(its collection declares an ABS axis plus the whole consumer usage range, BTN_* codes included), so KDE
never delivers them to windows. Some of them (`KEY_SELECT`, `KEY_CAMERA_ACCESS_*`, `KEY_DATABASE`) are
also above keycode 247 and invisible to xkb and shortcut settings anyway.

So the tool grabs that evdev device (`EVIOCGRAB`, matched by the remote's Bluetooth address) and sends
the mapped keys through a uinput keyboard named `<remote> Mapped Keys`. Nothing is installed: the grab
and the virtual keyboard live as long as the process, and the remote is grabbed again after reconnects.
This needs read access to `/dev/input/event*` (group `input`) and write access to `/dev/uinput`;
`-nokeys` leaves the buttons alone.

Like remote-buddy, a button has a tap action and optionally a long-press action (held 0.55 s) or
"repeat", which keeps the tap keys down while the button is held so the desktop repeats them with its own
keyboard repeat settings. A button without a long-press action acts as soon as it goes down; only one
with a long-press action waits for the release or the 0.55 s to decide.

| button | evdev code (HID consumer usage) | tap | long press |
| --- | --- | --- | --- |
| `up` `down` `left` `right` | `KEY_UP` … (0x42–0x45) | same arrow key | repeat |
| `ok` | `KEY_SELECT` (0x41) | `enter` | `ctrl+enter` (send in chat apps) |
| `back` | `KEY_BACK` (0x224) | `esc` | |
| `home` | `KEY_HOMEPAGE` (0x223) | KWin `Overview` through kglobalaccel | |
| `mute` | `KEY_MUTE` (0xe2) | `enter` | |
| `volumeup` `volumedown` | `KEY_VOLUMEUP` / `KEY_VOLUMEDOWN` (0xe9 / 0xea) | same volume key | repeat |
| `youtube` | `KEY_CAMERA_ACCESS_DISABLE` (0x77) | `f5` (reload the page) | |
| `netflix` | `KEY_CAMERA_ACCESS_TOGGLE` (0x78) | `alt+f4` (close the window) | |
| `power` | `KEY_COFFEE` (0x19e) | `backspace` | repeat |
| `input` | `KEY_DATABASE` (0x189) | `playpause` | |

`-keys` changes some of them, as comma-separated `<button>=<action>` and `<button>.long=<action>`,
where the action is
* a key name such as `enter`, `f5`, `playpause`, `pageup` (see `keyCodes` in `keys.go`) or an evdev code,
* keys joined with `+`, pressed in order and released in reverse: `ctrl+w`, `alt+f4`,
* `exec:<command> <args...>`, run once, split at spaces without a shell,
* `none` to do nothing,
* for `.long` also `repeat`, which needs a tap action made of keys.

## remote behaviour
Measured on a compatible unit reporting HID version `0x011B` (`zhuhai_jieli` firmware, DIS
`CR PVT/MP0.0.1`); [remote-buddy](https://github.com/zfdang/remote-buddy) documents the same batch
(`docs/g9n9n-hardware-debugging.md`) and other G9N9N firmwares.

| event | what the remote does | what the tool does |
| --- | --- | --- |
| voice key held | `AUDIO_START 04 03 02 <id>` at once, audio from +0.32–0.36 s | starts vinput with the first audio |
| voice key released | audio stops at once, `AUDIO_STOP 00 02` only ~0.8–1.0 s later | ends after 200 ms without audio |
| quick tap | no audio at all, `AUDIO_STOP` after ~1.3 s | no audio 450 ms after the press: sends `MIC_OPEN` |
| after `MIC_OPEN` | audio from ~1.62 s after the tap | starts vinput with the first audio |
| pressed while hands-free | new `AUDIO_START 04 03 02 <id>`, its `AUDIO_STOP` ~2 s later | sends `MIC_CLOSE`, ends |
| `MIC_OPEN` stream at ~60 s | stops silently, `MIC_EXTEND` is ignored | ends after 500 ms without audio |

* The hands-free delay is the firmware's: `MIC_OPEN` at the press yields no audio, at +0.45 s it is ~0.13 s
  earlier than waiting for the tap's `AUDIO_STOP`, and `MIC_CLOSE` + `MIC_OPEN` is ~1 s later still.
  vinput is only started once audio flows, so its recording indicator shows when to speak.
* Likewise the first ~0.3 s after pressing to hold carry no audio.
* vinput reports recording at once but reads the microphone 3–16 ms later; the audio that arrives while it
  starts waits in the D-Bus signal queue and is written 30 ms after `StartRecording` returns.
* A hands-free utterance is limited to ~60 s on this firmware.

## example
```sh
# the remote is already paired and connected through the desktop's Bluetooth settings
go run ./cmd/atv-voice

# show every control notification and command
go run ./cmd/atv-voice -d

# several remotes paired, louder microphone
go run ./cmd/atv-voice -device F4:AE:A1:20:8D:51 -gain 18

# close the tab instead of the window, ok sends with a plain enter, and the power button locks the screen
go run ./cmd/atv-voice -keys 'netflix=ctrl+w,ok.long=none,power=exec:loginctl lock-session,power.long=none'
```

To start it with the session, as a systemd user service:
```sh
go build -o ~/.local/bin/atv-voice ./cmd/atv-voice
mkdir -p ~/.config/systemd/user
cat > ~/.config/systemd/user/atv-voice.service <<'EOF'
[Unit]
Description=Voice remote microphone for fcitx5-vinput
After=pipewire-pulse.service vinput-daemon.service

[Service]
ExecStart=%h/.local/bin/atv-voice
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
EOF
systemctl --user daemon-reload && systemctl --user enable --now atv-voice.service
```

## prompt history
```md
已通过蓝牙连接谷歌的 G9N9N 遥控器，能否作为当前电脑的语音输入设备使用
准备好了，开始录 5 秒音频测试输入
能听清，能否结合现有的 fcitx5-vinput 进行输入
~/Git/gh/remote-buddy/ 可适当作为参考，其中涉及部分 HID 版本 0x011B zhuhai_jieli 杰理兼容款遥控器的适配问题
持续按下识别正常，轻点后再轻点结束，期间的前几个字会识别不到，后面几个字识别正常
现在轻点依旧是立即弹出“正在录音”，且未听到提示音，如果能延迟显示“正在录音”的话就不需要提示音
测试正常，其他遥控器按键能否进行映射
只有语音键没按，其他的都按了一遍
当前按键均未生效，例如文本编辑器中按上下左右并不能移动光标
对系统侵入性最小的映射方案有哪些
用方案 A 由 atv-voice 独占设备，方向键对应上下左右，确认键改成 Enter，返回键对应 Esc，主页键对应打开 https://www.google.com，静音键也是 Enter，音量键对应音量调整，
YouTube 键对应网页刷新，Netflix 键对应关闭窗口，电源键对应锁屏，输入源对应媒体播放暂停
参考截图中的按键映射方案，保留 静音/YouTube/Netflix 键当前映射
```
