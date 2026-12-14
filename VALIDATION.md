# Validation

Release checks run on 2026-12-13 with `GOWORK=off`, wgpu v0.35.7, gpucontext v0.32.1, gputypes v0.9.2, and naga v0.22.8.

## Test systems

| Backend | System |
| --- | --- |
| Metal | Apple M5 Max, macOS 27.2.1, Go 1.27.5 |
| Browser WebGPU | Chrome 158.0.8127.108 on the same Mac, adapter `vendor=apple architecture=metal-3 fallback=false` |
| Vulkan | NVIDIA GB10, driver 580.178.04, Ubuntu 24.04.5 arm64, Go 1.27.4, Khronos validation layer 1.4.328 (synchronization validation enabled) |

## Integration branch

On 2026-12-13, the following gates passed with `GOWORK=off`, the published
`github.com/neomantra/wgpu` fork at `v0.0.0-20261213223344-84bcc0aa131c`
(`local/v0.35.7-fixes`, rebased onto `wgpu v0.35.7`), and upstream
`naga v0.22.8`:

| Gate | Result |
| --- | --- |
| `GOWORK=off task validate` on Mac | CI passed. Metal passed 89 top-level tests and Chrome passed 86, with zero skips on both. |
| `task test-vulkan-remote HOST=dwarfspark.local` on GB10 | 89 passed, zero skipped, zero Khronos synchronization validation errors. |
| `GOWORK=off task fuzz-smoke` | All four native targets passed, 10 seconds each. |

On GB10, two color clears in one encoder (`TestClearFrameColorTwice`) return
the expected green pixel on published upstream wgpu but produce a
write-after-write synchronization validation error without the fork's
render-pass subpass dependency. Clearing depth in two successive `Render`
calls (`TestConsecutiveFrameDepthClears`) passes on both upstream and the
integration branch. In a GPU-hidden Mac process, default construction
returned `ErrNoAdapter` and `ForceFallback: true` selected the software
renderer.

Earlier on November 30, the `v0.35.6`-based fork at `a5928139318c` (with
upstream `naga v0.22.7`) also passed all three gates with 89 Metal, 86
Chrome, and 89 GB10 Vulkan tests, and a separate six-frame Xlib swapchain
probe completed with zero validation errors on both GB10 and lavapipe.

## Results on published v0.7.0 (upstream wgpu v0.35.7)

| Check | Result |
| --- | --- |
| `GOWORK=off task ci` | Passed native race tests, native and WASM vet, WASM build, and Node helper tests |
| `GOWORK=off task test-gpu` on Metal | 88 passed, 0 skipped |
| `GOWORK=off task test-browser` in headless Chrome | 85 passed, 0 skipped |
| `task test-vulkan-remote HOST=dwarfspark.local` | 88 passed, 0 skipped, 0 Khronos synchronization validation errors |
| `GOWORK=off task fuzz-smoke` | All four targets passed, 10 seconds per target |

Counts include top-level tests and native fuzz targets. Subtests and individual
seeds are excluded. Chrome runs one browser-specific test. The four fuzz
targets run natively because Go reads seed directories from the filesystem.

### Historical results on wgpu v0.35.6 (2026-11-29)

Before adding `TestConsecutiveFrameDepthClears` and upgrading to wgpu v0.35.7
and naga v0.22.8, the 2026-11-29 run on published wgpu v0.35.6 and naga v0.22.7
passed 87 Metal tests, 84 Chrome tests, 87 GB10 Vulkan tests with zero
validation errors, and all four fuzz targets.

### Local compiler validation

With wgpu at the v0.35.6 tag (`01d4dfa`) and the local naga v0.22.7 fix
(`4d541ee`), `task validate` passed on the Mac. The GB10 Vulkan suite passed
with Khronos synchronization validation enabled and zero validation errors.
On the Apple M5 Max, the original runtime-input shader returned
`0xffffffff` for `firstLeadingBit(0xffffffffu)` with released naga and
`31` with the fix. The signed all-ones case still returned `-1`.

The same workspace with local wgpu commit `aded1d2` passed `task validate`
on the Mac and the GB10 Vulkan gate with zero validation errors. On the M5
Max, a WGSL compute shader divided 200,000 seeded pairs of `float32` inputs.
Go and Metal differed on 57,150 quotients with default compilation, by at
most 2 ULP. With `ShaderModuleDescriptor.MetalSafeMath` enabled for that
module, all 200,000 results matched. The compatibility path for older Metal runtimes
has yet to be exercised on hardware.

## What the tests cover

- Rendering with and without depth, resizing, and frame sequence numbers.
- Texture upload, sampling, updates, and readback.
- A failed resize preserving the old target.
- Rejection of oversized uploads and mismatched updates before reading pixels.
- Cancellation while queued, after drawing, and during readback.
- A successful frame after cancellation or a failed draw callback.
- Repeated readback and drawing with the previous frame's contents.
- Rejection of readback before the first draw to a target.

## Vulkan layouts

Correct pixels alone do not prove that texture layouts are valid. The
Vulkan tests also run with the Khronos validation layer. `task test-vulkan`
fails if the layer reports an error, does not load, or the tests use a
backend other than Vulkan.

At commit `4535473` the GB10 produced the expected pixels but reported 83
validation errors. In 44 cases an explicit barrier named `GENERAL` as the old
layout of a color attachment in `COLOR_ATTACHMENT_OPTIMAL`
(`VUID-VkImageMemoryBarrier-oldLayout-01197`). In the other 39, a draw
expected to sample mip levels that were still in transfer layouts
(`VUID-vkCmdDraw-None-09600`).

wgpu v0.35.6 tracks the subresources used by render passes, bind groups,
queue writes, and copies. The renderer now relies on those transitions for
readback and renders each mip level directly from a view of its predecessor.
With these changes the full GB10 suite passed under the same validation layer
with zero errors.

To repeat the tests:

```sh
task test-vulkan                         # on Linux with Vulkan
task test-vulkan-remote HOST=gpu-host    # replace gpu-host with your SSH host
```

The script uses an installed validation layer. If none is available, it
unpacks the `vulkan-validationlayers` package under `~/.cache/ntgpuimage`
on the test machine without installing it system-wide.

## Historical results with wgpu v0.34.5

The September 27 baseline used naga v0.19.0. Metal on the Apple M3 Max passed
37 tests and skipped one, Chrome 154 passed 39, and the GB10 passed 38 with
zero validation errors. Both Metal examples produced the inspected PNGs.
The dated findings below describe the implementation used for those runs.

### Render-target textures

Run on 2026-10-13 on the GB10 with wgpu v0.34.5, naga v0.19.0 and
validation layer 1.4.328: `task test-vulkan-remote`, 51 tests, 0 validation
errors, after these findings in wgpu v0.34.5:

- A render pass leaves an attachment that also has `TextureBinding` usage
  in `GENERAL` (`hal/vulkan/command.go`, `offscreenFinalLayout`), while
  sampler descriptors are written as `SHADER_READ_ONLY_OPTIMAL`. Sampling
  straight after the pass reported `VUID-VkDescriptorImageInfo-imageLayout-00344`.
  `Frame.RenderTo` now moves the texture to the sampled layout after the
  pass, and back to `GENERAL` before the next one, which a pass with
  `LoadOp` `Load` expects. The barrier names `StorageBinding`, the only
  usage gogpu maps to `GENERAL`.
- The usage tracker records the attachment usage and, before any later
  submission that copies from the texture, records its own transition from
  `COLOR_ATTACHMENT_OPTIMAL`. Nothing in the command buffer runs before it,
  so a direct copy from a drawn texture reported `VUID-vkCmdDraw-None-09600`
  on every readback and on the next pass. `Texture.ReadPixels` on a drawn
  texture now samples it into a scratch target without `TextureBinding`
  usage and copies from that, following the main target's pattern.
- A `Render` frame whose draw callback never attaches the main target left
  it undefined before the transition that precedes the readback copy. The
  target is now moved to the attachment layout before the first draw.
- A pipeline layout released right after pipeline creation is still used
  by `vkCmdBindDescriptorSets` on Vulkan. Metal did not object.

The three examples, including `examples/twopass`, also ran on the same
system under the layer with 0 validation errors.

### sRGB and Float16 textures

Run on 2026-10-14 on the systems above, with the same wgpu and naga:
`task test-gpu` on Metal, 54 pass and 1 skip (`TestDerivedUVShader`);
`task test-browser`, 56 pass; `task test-vulkan-remote`, 55 pass and 0
validation errors; `task ci` passes.

- `TestSRGBTextureFiltersInLinearLight` samples halfway between a black and
  a white texel. An `SRGB` texture gives 0.5 linear, re-encoded 188; a plain
  one gives encoded 0.5, 128.
- `TestSRGBTextureRoundTrip` reads all 256 byte values back unchanged after
  an upload, after `Update`, and after a pass has drawn into the texture,
  with and without depth, which covers both the copy and the blit path.
- `TestRenderIntoSRGBTarget` writes linear 0.5, and separately blends white
  at half alpha over black. Both read back 188 from an `SRGB` target and
  128 from a plain one.
- `TestFloat16RenderTarget` keeps a value of 2.0 through `textureLoad` and
  clamps it on readback.

When the readback blit for an `SRGB` texture wrote to an `RGBA8Unorm`
scratch target, the round trip returned decoded values, for example 26 for
a stored 90. The blit now writes to an sRGB scratch target, which encodes
the texels again.

Two upstream problems showed up on Vulkan. Neither comes from the new
formats:

- The first version of `TestSRGBTextureRoundTrip` shared one renderer
  across its cases and reported `VUID-vkCmdDraw-None-09600`: a submission
  expected a texture in `TRANSFER_SRC_OPTIMAL` while it was still
  `UNDEFINED`. `Texture.Release` frees the texture's tracker index
  ([texture_native.go#L67-L75](https://github.com/gogpu/wgpu/blob/v0.34.5/texture_native.go#L67-L75)),
  but nothing calls `DeviceTracker.RemoveTexture`
  ([device_tracker.go#L106-L110](https://github.com/gogpu/wgpu/blob/v0.34.5/core/device_tracker.go#L106-L110)),
  so the next texture given that index inherits the last usage of the
  closed one. Its first submission then starts with a barrier from that
  usage. The same error reproduces with plain `RGBA8Unorm` textures and the
  v0.2.0 API: read one back by copy, close it, then create, update and draw
  into another. It disappears when the closed texture was never copied
  from. The test now gives each case its own renderer; the library does not
  yet work around the defect.
- `New` fails about one run in ten, in a different test each time, with
  `create staging buffer: ... vkMapMemory returned null pointer (BUG-VK-001)`
  ([device.go#L421](https://github.com/gogpu/wgpu/blob/v0.34.5/hal/vulkan/device.go#L421)).
  Unmodified v0.2.0 fails the same way, once in ten runs. The 55-pass run
  above is one without it.

### Uploaded mipmaps and sampler addressing

Run on 2026-10-14 with the pinned wgpu v0.34.5:

- `task ci` passes (race tests, native/WASM vet, WASM build, Node tests).
- The full native GPU suite passes on an Apple M5 Max Metal adapter, with the
  existing `TestDerivedUVShader` skip. The Chrome WebGPU suite passes on the same
  machine. Final focused tests for partial chains and independent addressing
  also pass on both.
- The mip upload/update, minified checker, address-axis, and sRGB round-trip
  tests pass on Mesa Vulkan llvmpipe in an Ubuntu 24.04 arm64 Docker container
  with the Khronos validation layer enabled and no validation errors. The
  adapter reports CPU; this does not establish hardware Vulkan support for mips.

Tests cover explicit mip selection, `textureSampleGrad`, trilinear blending,
nearest mip selection, clamping to the last supplied level of a partial chain,
repeat across a bilinear seam, negative/mirrored coordinates on each axis, and
regeneration after Update. A 64x64 repeating checker minified beyond its last
level resolves to gray for both plain and sRGB textures. Supplied per-level alpha
is preserved. CPU tests cover linear-light sRGB averaging, optional alpha
weighting, rebased image bounds, narrow and odd dimensions, and rejecting an
invalid lower level before packing any pixels.

`TextureOptions.Anisotropy` was also checked on these three backends. Sampler
creation and sampling pass for ordinary uploads, supplied mip levels, and
RGBA8, sRGB, and Float16 render targets at 0, 1, 2, and 16. Unit tests reject
values above 16 and anisotropy above 1 with nearest filtering. The Mesa run
confirmed the Khronos validation layer was loaded and reported no validation
errors.

`TestAnisotropyGrazingChecker` projects a repeating 512×512 checker onto a
horizontal plane in perspective and measures RMS contrast in a far band. The
same mip chain is used with anisotropy off and at 16x:

| Backend | Off | 16x |
| --- | ---: | ---: |
| Metal, Apple M5 Max | 61.95 | 82.39 |
| Chrome WebGPU, Apple adapter | 61.95 | 82.39 |
| Mesa Vulkan llvmpipe | 63.24 | 84.49 |

The test requires a contrast increase rather than exact pixels because
anisotropic sampling quality varies by implementation.

Render-target mip generation was excluded here; see the next section.

### Mipmapped render targets

Run on 2026-10-18 with the pinned wgpu v0.34.5. `TextureOptions.Mipmaps`
with `RenderTarget` regenerates the chain on the GPU after each
`Frame.RenderTo` and `Update`; `mipgen_target.go` describes the filter.

- `TestRenderTargetMipLevelsMatchMipChain` draws a ramp/checker/alpha pattern
  into 64×32 plain, sRGB, sRGB+depth, and Float16+depth targets and compares
  every generated level with `MipChain` of the level-0 readback. The largest
  per-channel difference over the six generated levels was 2/255 for the
  8-bit targets (alpha on Metal and Chrome; alpha and blue on Vulkan) and
  1/255 for Float16, on Metal (Apple M5 Max), in Chrome WebGPU, and on Vulkan
  (NVIDIA GB10); the test asserts 2/255.
- A 97×61 target produces seven levels down to 1×1 with a solid fill exact at
  every level. A minified sample over a one-texel checker resolves to the
  chain average for plain and sRGB targets, so the sampler reaches the
  generated levels. `Update` regenerates on the GPU, `UpdateLevels` keeps the
  supplied levels until the next pass, a supplied chain with `RenderTarget`
  regenerates on `RenderTo`, a failed callback leaves the renderer usable, and
  a second `RenderTo` into the same target in one frame is rejected before its
  callback runs.
- `TestRenderTargetMipUpdateFirst` (added 2026-10-19) makes `Update` the first
  write to a blank mipmapped target. Under the validation layer this reported
  `VUID-vkCmdDraw-None-09600` for every level below 0: `WriteTexture` moves
  only the level it writes, so the lower levels were still undefined while the
  generation pass transitioned them from the sampled layout. The texture now
  tracks whether its lower levels have been filled and starts them from the
  undefined layout until then. Zero validation errors after the fix.
- `task ci` passes. The full native suite passes on Metal (with the existing
  `TestDerivedUVShader` skip) and in Chrome. `task test-vulkan-remote` passes
  on the NVIDIA GB10 under the Khronos validation layer with zero validation
  errors.

Two defects in gogpu v0.34.5 shaped the implementation, both found under the
validation layer:

- Every texture view reports the base texture's size. The Vulkan backend
  sizes a pass's framebuffer from the first color attachment's view, and the
  core layer compares attachment sizes the same way, so a mip view cannot be
  a correct render attachment (`VUID-VkFramebufferCreateInfo-flags-04533`
  would follow on Vulkan; the core layer rejects a second attachment of the
  real size). Each level is instead drawn into a one-level scratch target of
  its own size and copied into the mip level with explicit per-level layout
  transitions.
- The submit-time usage tracker records one usage per texture per submission
  and records a whole-texture barrier from the held usage to the new one
  unless both are the same hardware-ordered usage. Ending a frame with the
  level copies left the texture held at copy destination, which is not
  ordered, so every later generating frame began with a
  `TRANSFER_DST_OPTIMAL` to `TRANSFER_DST_OPTIMAL` barrier on a texture
  resting in `SHADER_READ_ONLY_OPTIMAL`, and `VUID-vkCmdDraw-None-09600` was
  reported for every level. Each generation now ends with a one-texel copy
  from the last level into a 256-byte sink buffer: copy source is ordered,
  so later frames merge without a barrier.

### Mip generation fast paths

Run on 2026-10-18 with the pinned wgpu v0.34.5, after adding the 2×2 box
reduction and the threshold-table sRGB encoder:

- `TestMipChainMatchesGeneralFilter` compares every level of `MipChain` byte for
  byte against the unchanged general area filter for all four option
  combinations over 1×1, 1×N, N×1, even, odd, non-square, mixed, and 512×512
  chains, using adversarial alpha/color fixtures, opaque fixtures, nonzero
  bounds with wider strides, and source-immutability checks. Other image types
  (RGBA, Gray, RGBA64, NRGBA64) and zero-alpha blocks are covered separately.
- `TestEncodeSRGB*` steps through every rounding threshold, the transfer-function
  junction, and the guard-band edges by neighbouring float64 values, every
  two-tap opaque average, and millions of random uniform, four-tap, and
  alpha-weighted averages. No input differs from the float64 transfer function.
- `task ci` passes. The native GPU suite, including the mip upload, automatic
  mipmap, minified checker, and anisotropy tests that sample generated chains,
  passes on an Apple M5 Max Metal adapter (with the existing `TestDerivedUVShader`
  skip) and in Chrome WebGPU on the same machine. `task test-vulkan-remote`
  passes on an NVIDIA GB10 Vulkan adapter under the Khronos validation layer
  with zero validation errors; this is a hardware adapter, unlike the earlier
  llvmpipe run.
- Software/GPU parity is by construction: nt3d samples the same `MipChain`
  levels the GPU uploads, and those bytes are unchanged.

Measurements are in `benchmarks/2026-10-18-mipchain.txt`.

## Cancellation

Tests cover calls that expire while queued and contexts cancelled during
drawing. Native readback polls when the context can be cancelled; a
background context uses a blocking wait.

A cancelled native map exposed an upstream bug: the next map on the same
staging buffer could fail with `map canceled`. The library replaces the
buffer after a failed or cancelled wait.

`TestRenderCancelledDuringReadback` tries 40 deadlines while rendering a
2048 by 2048 frame, then checks that the next frame succeeds. In five Metal
runs, 2 or 3 deadlines per run expired during the map wait. Chrome runs
caught between 0 and 2. The inspected Vulkan run caught none. A passing
run therefore does not always exercise cancellation during mapping.

On Metal at 640 by 400 over 2,000 frames, readback took 0.56 ms per frame
with `context.Background()` and 0.67 ms with a cancellable context.

## Metal shader workaround

naga v0.19.0 generates invalid Metal source for arithmetic on a component
of an indexed `let` or `const` array, such as `p[i].x * 0.5`. Its bounds
check lacks parentheses, so multiplication applies to the fallback value.

The examples and texture tests list UV coordinates explicitly to avoid
this bug. `TestDerivedUVShader` uses the affected expression and skips on
Metal when pipeline creation fails. The test passes in Chrome and on Vulkan.
The test passes on Metal with naga v0.22.7 and v0.22.8.

## Not tested

- DX12, GLES, and browsers other than Chrome.
- Vulkan devices other than the NVIDIA GB10.
- Cancellation during a Vulkan map wait; the inspected run completed too
  quickly to exercise it.
