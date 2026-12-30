# Sensei runtime

The Surface runs three persistent services:

- `sensei-cnc-proxy.service` — a `jakkra` user service for the proxy and web UI.
- `sensei-ustreamer.service` — a system service that runs the C920 streamer as
  `jakkra` with the `video` supplementary group.
- `sensei-kiosk.service` — a `jakkra` graphical-session service that keeps the
  local Firefox dashboard in kiosk mode.

The private proxy configuration belongs in `~/.config/sensei/proxy.env` and is
intentionally not stored in Git. Start from `user/proxy.env.example` and keep
the file mode at `0600`.

## Development and local release

Keep the installed services running while editing and testing the working copy.
Run focused or full tests as appropriate. When a change is ready for the live
Surface, run:

```sh
scripts/update-sensei-proxy.sh
```

It builds a candidate binary, retains one previous binary under
`~/.local/share/sensei/releases/`, restarts only the proxy, checks the local
API, and automatically restores the previous binary if that health check fails.
The camera and kiosk stay running during a proxy update.

## Camera resolution and focus

The bundled C920 unit requests 1920×1080 MJPEG at 15 fps. It starts even
if the camera is absent at boot so the streamer can wait for a later USB
connection. Keep both URLs in the private proxy environment.

```sh
CNC_CAMERA_EXTERNAL_URL=http://127.0.0.1:8081/stream
CNC_CAMERA_EXTERNAL_STATUS_URL=http://127.0.0.1:8081/state
CNC_CAMERA_EXTERNAL_MODE=mjpeg
CNC_CAMERA_EXTERNAL_DEVICE=/dev/v4l/by-id/usb-046d_HD_Pro_Webcam_C920_46EAAC8F-video-index0
```

The status endpoint distinguishes real video from a fallback JPEG. On an
existing installation, merge the status URL into the private environment and
update the installed streamer unit separately. The proxy release script leaves
both files untouched. Remove old startup commands that force focus to 5.
Schedule unit reloads and service restarts while the machine is idle.

The proxy checks V4L2 readback and saves the chosen settings in
`camera-settings.json` in its data directory. It reapplies saved settings
at startup and on detected device reconnect. Set the same stable device
path in the streamer unit and proxy environment. The proxy user needs access
to that device through the `video` group and `v4l2-ctl` on PATH. Inspect
the camera controls with this command.

```sh
v4l2-ctl -d /dev/v4l/by-id/usb-046d_HD_Pro_Webcam_C920_46EAAC8F-video-index0 --list-ctrls-menus
```

For this C920, `focus_automatic_continuous` is the autofocus switch and
`focus_absolute` accepts values from 0 to 250 in steps of 5. Use Overview
to save a focus setting.
Direct `v4l2-ctl` adjustments only change the current device state.
