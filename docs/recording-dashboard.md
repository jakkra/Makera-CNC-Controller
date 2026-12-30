# Recording dashboard

The dashboard works in the normal controller UI and as an OBS Browser Source.
The proxy saves named layouts so another computer can open the same view.
The normal dashboard includes machine controls. Embed mode only changes the
presentation. Use `-api-read-only` for an observer API and keep the independent
WebDAV listener restricted to trusted clients.

## Saved layouts and URLs

Use **New** or **Configure** in the Dashboard toolbar to choose:

- panel visibility and display order;
- job-focused, grid, or stacked organization;
- comfortable or compact density;
- solid or transparent background;
- the number of G-code lines shown around the current instruction; and
- which saved layout is the default.

Each layout has a stable ID. Renaming its display name does not break its URL.
The two copy buttons produce the normal and recording URLs:

```text
http://127.0.0.1:8420/dashboard?profile=overview
http://127.0.0.1:8420/dashboard?profile=overview&embed=1
```

`profile` loads the saved organization. `embed=1` removes the proxy header,
tabs, layout toolbar, alarm strip, and transient notification overlay so the
dashboard fills the browser source. If the referenced profile no longer
exists, the configured default layout is used.

## OBS setup

1. Configure and save the layout in the regular Dashboard tab.
2. Select **OBS link** to copy its embed URL.
3. Add an OBS **Browser** source and paste that URL.
4. Set the browser source dimensions to the dimensions used by the scene. The
   dashboard reorganizes at narrower widths; a 16:9 source keeps the
   job-focused layout in its intended two-column form.
5. Select a transparent layout when the machine information should overlay
   video. Use a solid layout when the dashboard is the complete scene.

When API authentication is enabled, the Browser Source must authenticate like
any other browser client. Do not place credentials in a URL or expose an
unauthenticated proxy beyond loopback or a trusted network.

## Camera sources

Each viewer connects to the proxy. The kiosk, another browser and OBS share a
camera session when they request the same feed. The proxy drops intermediate
frames for a slow viewer. Use the existing API authentication on every route.
A reverse proxy needs to forward WebSocket upgrades and stream HTTP responses
without buffering them.

| Source | Dashboard WebSocket | Direct HTTP viewer |
|---|---|---|
| Built-in Z1 | `/api/camera/builtin/ws` | Use the dashboard |
| External webcam | `/api/camera/external/ws` | `/api/camera/external` |
| GoPro preview | `/api/actioncam/live/ws` | `/api/actioncam/live` |

`GET /api/cameras` reports configuration and optional webcam health. The
Z1 uses `stream_url` for its socket. External and GoPro sources expose
`frames_url` for the dashboard and preserve `stream_url` for HTTP. A
multipart webcam response supplies a continuous stream. A still returns one
image to HTTP clients and is polled every 1.5 seconds for dashboard viewers.
Direct HTTP clients need their own signal checks and reconnect handling.

A green **Live** badge requires a decoded frame. The age beside it measures
time since the browser received that frame. After eight seconds without a
fresh picture, the dashboard hides the old frame and reconnects. With
[uStreamer health configured](../ops/systemd/README.md), missing video
shows **Offline** even when a placeholder image is available. If the health
check fails, a previously verified feed can remain visible as **Unknown**.
A positive health result needs a fresh frame before **Live** returns.
Snapshot and focus actions require a live feed. Frame age measures delivery
and cannot detect a camera repeatedly sending the same picture.

Select GoPro to open its preview. A GoPro in use for capture temporarily
yields the main view to an available webcam or Z1. When capture finishes,
a selected GoPro can return to preview. Continuous video ignores saved
time-lapse clip preferences. Manual takeover lasts until control is handed
back or the job ends. A recording kept after the job remains under operator
control.

## Live data and large G-code files

The dashboard receives each newly observed machine status through the proxy's
server-sent event stream, with the existing periodic status request retained as
a connection fallback. The machine panel contains work and machine position,
feed, spindle, temperatures, tool, connection, job progress, and timing.

The telemetry panel displays optional fields only when the firmware reports
them. Depending on the machine and active features this can include rotary
axes, wireless-probe voltage, vacuum and air state, bed-clean and external
outputs, laser state and power, ATC operation, auto-leveling delta, and
controller model and coordinate modes. A reported machine alarm and its
recovery class are also retained in the recording layout.

Large jobs are bounded at every browser surface:

- the complete-job overview supplied with the active-job summary is displayed
  immediately;
- full-resolution toolpath segments continue loading in pages and replace that
  overview when ready; and
- the G-code stream requests only the source page containing the current
  instruction and keeps a small number of source pages in memory.

This means an OBS scene can remain open for a full job without loading or
rendering several megabytes of source text at once.
