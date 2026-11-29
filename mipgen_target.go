package ntgpuimage

import (
	"context"
	"errors"
	"image"

	"github.com/gogpu/gputypes"
	"github.com/gogpu/wgpu"
)

// GPU mip generation for render targets.
//
// After Frame.RenderTo draws level 0 of a mipmapped render target, each
// lower level is drawn by one render pass that samples the level above it
// with a linear, clamping sampler at the destination texel centers. When a
// level halves exactly, each tap sits on the corner shared by four source
// texels, so the bilinear sample is their 2×2 box average. When a source
// dimension is odd the tap still lands at the destination texel's center,
// so it blends the two or four nearest source texels with the bilinear
// weights that position gives and never reads past the edge. An SRGB
// target is sampled through its sRGB view, so the average is taken in
// linear light and encoded again on write, like MipChain with SRGB; alpha
// is not weighted into RGB, like MipChain without AlphaWeighted.
//
// Each pass samples a single-level view and writes to the next mip level.
// wgpu tracks both subresources and inserts the required layout transitions.

// downsampleShader draws the full target, sampling level 0 of the bound
// view (one level of the chain) at the destination texel centers. UVs are
// listed explicitly for the same naga reason as blitShader.
const downsampleShader = `
@group(0) @binding(0) var tex: texture_2d<f32>;
@group(0) @binding(1) var samp: sampler;
struct Out { @builtin(position) pos: vec4<f32>, @location(0) uv: vec2<f32> };
@vertex fn vs_main(@builtin(vertex_index) i: u32) -> Out {
	let p = array<vec2<f32>, 6>(
		vec2<f32>(-1.0, 1.0), vec2<f32>(1.0, 1.0), vec2<f32>(1.0, -1.0),
		vec2<f32>(-1.0, 1.0), vec2<f32>(1.0, -1.0), vec2<f32>(-1.0, -1.0));
	let uv = array<vec2<f32>, 6>(
		vec2<f32>(0.0, 0.0), vec2<f32>(1.0, 0.0), vec2<f32>(1.0, 1.0),
		vec2<f32>(0.0, 0.0), vec2<f32>(1.0, 1.0), vec2<f32>(0.0, 1.0));
	var o: Out;
	o.pos = vec4<f32>(p[i], 0.0, 1.0);
	o.uv = uv[i];
	return o;
}
@fragment fn fs_main(o: Out) -> @location(0) vec4<f32> {
	return textureSampleLevel(tex, samp, o.uv, 0.0);
}`

// levelSize returns the dimensions of a mip level.
func levelSize(w, h, level int) (int, int) {
	for range level {
		w, h = max(1, w/2), max(1, h/2)
	}
	return w, h
}

// sampledPipelineLayout returns the pipeline layout with only the sampled
// image bind group, shared by the readback blit and mip generation. It runs
// on the executor; the layout is released with the device.
func (r *Renderer) sampledPipelineLayout() (*wgpu.PipelineLayout, error) {
	if r.blitLayout != nil {
		return r.blitLayout, nil
	}
	if r.sampledLayout == nil {
		return nil, &Error{Op: "create sampled pipeline layout", Err: errors.New("no sampled texture layout")}
	}
	layout, err := r.device.CreatePipelineLayout(&wgpu.PipelineLayoutDescriptor{Label: r.label + ":sampled-image", BindGroupLayouts: []*wgpu.BindGroupLayout{r.sampledLayout}})
	if err != nil {
		return nil, &Error{Op: "create sampled pipeline layout", Err: err}
	}
	r.blitLayout = layout
	return layout, nil
}

// mipSamplerHandle returns the linear, clamping, single-level sampler that
// mip generation reads with, creating it on first use on the executor.
func (r *Renderer) mipSamplerHandle() (*wgpu.Sampler, error) {
	if r.mipSampler != nil {
		return r.mipSampler, nil
	}
	sampler, err := r.device.CreateSampler(&wgpu.SamplerDescriptor{
		Label: r.label + ":mip-sampler", AddressModeU: gputypes.AddressModeClampToEdge, AddressModeV: gputypes.AddressModeClampToEdge,
		MagFilter: gputypes.FilterModeLinear, MinFilter: gputypes.FilterModeLinear, MipmapFilter: gputypes.FilterModeNearest, Anisotropy: 1,
	})
	if err != nil {
		return nil, &Error{Op: "create mip sampler", Err: err}
	}
	r.mipSampler = sampler
	return sampler, nil
}

// downsamplePipeline returns the mip generation pipeline writing format,
// creating it on first use on the executor.
func (r *Renderer) downsamplePipeline(format gputypes.TextureFormat) (*wgpu.RenderPipeline, error) {
	if p := r.mips[format]; p != nil {
		return p, nil
	}
	layout, err := r.sampledPipelineLayout()
	if err != nil {
		return nil, err
	}
	if r.mipModule == nil {
		module, err := r.device.CreateShaderModule(&wgpu.ShaderModuleDescriptor{Label: r.label + ":mip-downsample", WGSL: downsampleShader})
		if err != nil {
			return nil, &Error{Op: "create mip shader", Err: err}
		}
		r.mipModule = module
	}
	pipeline, err := r.device.CreateRenderPipeline(&wgpu.RenderPipelineDescriptor{
		Label:       r.label + ":mip-downsample",
		Layout:      layout,
		Vertex:      wgpu.VertexState{Module: r.mipModule, EntryPoint: "vs_main"},
		Fragment:    &wgpu.FragmentState{Module: r.mipModule, EntryPoint: "fs_main", Targets: []gputypes.ColorTargetState{{Format: format, WriteMask: gputypes.ColorWriteMaskAll}}},
		Primitive:   gputypes.PrimitiveState{Topology: gputypes.PrimitiveTopologyTriangleList, CullMode: gputypes.CullModeNone},
		Multisample: gputypes.DefaultMultisampleState(),
	})
	if err != nil {
		return nil, &Error{Op: "create mip pipeline", Err: err}
	}
	if r.mips == nil {
		r.mips = make(map[gputypes.TextureFormat]*wgpu.RenderPipeline)
	}
	r.mips[format] = pipeline
	return pipeline, nil
}

// allocateMipTargets creates the attachment view and sampled bind group for
// each level. Its caller releases partially allocated resources on error.
func (t *Texture) allocateMipTargets() error {
	r := t.r
	sampler, err := r.mipSamplerHandle()
	if err != nil {
		return err
	}
	t.levelViews = make([]*wgpu.TextureView, t.mipLevels)
	t.levelGroups = make([]*wgpu.BindGroup, t.mipLevels)
	for level := range t.mipLevels {
		t.levelViews[level], err = r.device.CreateTextureView(t.texture, &wgpu.TextureViewDescriptor{
			Label: r.label + ":mip-level", BaseMipLevel: uint32(level), MipLevelCount: 1, ArrayLayerCount: 1,
		})
		if err != nil {
			return &Error{Op: "create mip level view", Err: err}
		}
		t.levelGroups[level], err = r.device.CreateBindGroup(&wgpu.BindGroupDescriptor{
			Label: r.label + ":mip-level-group", Layout: r.sampledLayout,
			Entries: []wgpu.BindGroupEntry{{Binding: 0, TextureView: t.levelViews[level]}, {Binding: 1, Sampler: sampler}},
		})
		if err != nil {
			return &Error{Op: "create mip level group", Err: err}
		}
	}
	return nil
}

func (t *Texture) releaseMipTargets() {
	for _, g := range t.levelGroups {
		if g != nil {
			g.Release()
		}
	}
	for _, v := range t.levelViews {
		if v != nil {
			v.Release()
		}
	}
	t.levelGroups, t.levelViews = nil, nil
}

// generatesMips reports whether RenderTo, and Update where allowed, fill this
// texture's chain on the GPU: every render target with more than one level,
// whether the chain was allocated by Mipmaps or supplied to UploadTextureLevels.
func (t *Texture) generatesMips() bool { return t.renderTarget && t.mipLevels > 1 }

// generateMips draws each level from its predecessor in the same encoder.
func (t *Texture) generateMips(enc *wgpu.CommandEncoder) error {
	pipeline, err := t.r.downsamplePipeline(t.format)
	if err != nil {
		return err
	}
	for level := 1; level < t.mipLevels; level++ {
		pass, err := enc.BeginRenderPass(&wgpu.RenderPassDescriptor{
			Label:            t.r.label + ":mip-downsample",
			ColorAttachments: []wgpu.RenderPassColorAttachment{{View: t.levelViews[level], LoadOp: gputypes.LoadOpClear, StoreOp: gputypes.StoreOpStore}},
		})
		if err != nil {
			return &Error{Op: "begin mip pass", Err: err}
		}
		pass.SetPipeline(pipeline)
		pass.SetBindGroup(0, t.levelGroups[level-1], nil)
		pass.Draw(gputypes.DrawArgs{VertexCount: 6, InstanceCount: 1})
		if err := pass.End(); err != nil {
			return &Error{Op: "end mip pass", Err: err}
		}
	}
	return nil
}

// regenerateMips fills the chain from level 0 in its own submission, after
// Update has written level 0. It runs on the executor.
func (t *Texture) regenerateMips() error {
	r := t.r
	enc, err := r.device.CreateCommandEncoder(&wgpu.CommandEncoderDescriptor{Label: r.label + ":mip-regenerate"})
	if err != nil {
		return &Error{Op: "create encoder", Err: err}
	}
	if err := t.generateMips(enc); err != nil {
		enc.DiscardEncoding()
		return err
	}
	cmd, err := r.submit(enc)
	if err != nil {
		return err
	}
	r.device.Poll(wgpu.PollWait)
	r.device.FreeCommandBuffer(cmd)
	return nil
}

// readLevel reads one level back through the blit path, for tests. Levels
// above 0 need the per-level bind groups of a mipmapped render target.
func (t *Texture) readLevel(ctx context.Context, level int) (*image.NRGBA, error) {
	if t.r.closed.Load() {
		return nil, ErrClosed
	}
	var img *image.NRGBA
	var err error
	if runErr := t.r.exec.run(ctx, func() {
		r := t.r
		if t.closed || r.device == nil {
			err = ErrClosed
			return
		}
		if level < 0 || level >= t.mipLevels || (level > 0 && t.levelGroups == nil) {
			err = &Error{Op: "read level", Err: errors.New("no such readable level")}
			return
		}
		if !t.written {
			err = &Error{Op: "read level", Err: errors.New("nothing has been written to or drawn into the texture")}
			return
		}
		group := t.group
		if level > 0 {
			group = t.levelGroups[level]
		}
		w, h := levelSize(t.width, t.height, level)
		stride := alignedBytesPerRow(w)
		var staging *wgpu.Buffer
		staging, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{Label: r.label + ":level-readback", Size: uint64(stride * h), Usage: wgpu.BufferUsageCopyDst | wgpu.BufferUsageMapRead})
		if err != nil {
			err = &Error{Op: "create level readback buffer", Err: err}
			return
		}
		defer staging.Release()
		var enc *wgpu.CommandEncoder
		enc, err = r.device.CreateCommandEncoder(&wgpu.CommandEncoderDescriptor{Label: r.label + ":level-readback"})
		if err != nil {
			err = &Error{Op: "create encoder", Err: err}
			return
		}
		img, err = t.readByBlit(ctx, enc, staging, stride, group, w, h)
	}); runErr != nil {
		return nil, runErr
	}
	return img, err
}
