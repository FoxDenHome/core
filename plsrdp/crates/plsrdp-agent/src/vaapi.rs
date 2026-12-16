//! H.264 on the GPU: FFmpeg's `h264_vaapi` encoder on a VA-API render node.
//!
//! Frames are converted to NV12 (BT.601, limited range, as for OpenH264) on the CPU and
//! uploaded; the GPU does the encoding. No B-frames and a one-frame pipeline, so every
//! frame comes out as soon as it went in. The output is an Annex B stream with SPS and PPS
//! before each IDR frame, like OpenH264's.

use std::{
    ffi::{CStr, CString, c_int},
    path::Path,
    ptr,
};

use anyhow::{Context as _, bail};
use ffmpeg_sys_next as ff;

use crate::{capture::Frame, gfx::Yuv};

/// Frames between IDR frames when nothing asks for one earlier (100 s at 30 fps). A client
/// that lost a frame recovers by then at the latest.
const GOP: c_int = 3000;

/// The H.264 profiles we ask for, in order: constrained baseline decodes everywhere
/// (FreeRDP's OpenH264 decoder takes nothing else); main is what some GPUs offer instead.
const PROFILES: [&str; 2] = ["constrained_baseline", "main"];

fn err(code: c_int) -> String {
    let mut buf = [0 as std::ffi::c_char; 128];
    // SAFETY: av_strerror writes a NUL-terminated string of at most buf.len() bytes.
    unsafe {
        ff::av_strerror(code, buf.as_mut_ptr(), buf.len());
        CStr::from_ptr(buf.as_ptr()).to_string_lossy().into_owned()
    }
}

fn check(code: c_int, what: &str) -> anyhow::Result<c_int> {
    if code < 0 {
        bail!("{what}: {}", err(code));
    }
    Ok(code)
}

/// Owned FFmpeg objects, freed on drop.
struct BufferRef(*mut ff::AVBufferRef);

impl Drop for BufferRef {
    fn drop(&mut self) {
        // SAFETY: we own one reference; av_buffer_unref accepts null.
        unsafe { ff::av_buffer_unref(&mut self.0) }
    }
}

struct AvFrame(*mut ff::AVFrame);

impl AvFrame {
    fn new() -> anyhow::Result<Self> {
        // SAFETY: plain allocation.
        let f = unsafe { ff::av_frame_alloc() };
        if f.is_null() {
            bail!("out of memory");
        }
        Ok(AvFrame(f))
    }
}

impl Drop for AvFrame {
    fn drop(&mut self) {
        // SAFETY: we own the frame; av_frame_free accepts null.
        unsafe { ff::av_frame_free(&mut self.0) }
    }
}

struct Packet(*mut ff::AVPacket);

impl Drop for Packet {
    fn drop(&mut self) {
        // SAFETY: we own the packet; av_packet_free accepts null.
        unsafe { ff::av_packet_free(&mut self.0) }
    }
}

struct Codec(*mut ff::AVCodecContext);

impl Drop for Codec {
    fn drop(&mut self) {
        // SAFETY: we own the context; avcodec_free_context accepts null.
        unsafe { ff::avcodec_free_context(&mut self.0) }
    }
}

/// One encoder for one picture size.
pub struct Encoder {
    // Field order is drop order: the codec before the frames it uses, before the device.
    codec: Codec,
    packet: Packet,
    upload: AvFrame,
    frames: BufferRef,
    _device: BufferRef,
    yuv: Yuv,
    pts: i64,
    force_idr: bool,
    /// The profile the GPU took (for the log).
    pub profile: &'static str,
}

// SAFETY: the FFmpeg objects are only used through &mut self, from one thread at a time;
// FFmpeg contexts may move between threads.
unsafe impl Send for Encoder {}

impl Encoder {
    /// Open the encoder on `device` (a DRM render node) for `width` x `height` frames.
    pub fn new(device: &Path, width: u16, height: u16, bitrate: u32) -> anyhow::Result<Self> {
        // Even dimensions, as for OpenH264 (the bottom and right edge are repeated).
        let (w, h) = ((i32::from(width) + 1) & !1, (i32::from(height) + 1) & !1);
        let dev = CString::new(device.as_os_str().as_encoded_bytes()).context("device path")?;
        // SAFETY: each call gets valid pointers as documented; ownership of what FFmpeg
        // allocates is taken by the RAII wrappers right after.
        unsafe {
            let mut d = ptr::null_mut();
            check(
                ff::av_hwdevice_ctx_create(
                    &mut d,
                    ff::AVHWDeviceType::AV_HWDEVICE_TYPE_VAAPI,
                    dev.as_ptr(),
                    ptr::null_mut(),
                    0,
                ),
                "opening the VA-API device",
            )?;
            let device_ref = BufferRef(d);

            let f = ff::av_hwframe_ctx_alloc(device_ref.0);
            if f.is_null() {
                bail!("out of memory");
            }
            let frames = BufferRef(f);
            let fc = (*frames.0).data.cast::<ff::AVHWFramesContext>();
            (*fc).format = ff::AVPixelFormat::AV_PIX_FMT_VAAPI;
            (*fc).sw_format = ff::AVPixelFormat::AV_PIX_FMT_NV12;
            (*fc).width = w;
            (*fc).height = h;
            (*fc).initial_pool_size = 4;
            check(ff::av_hwframe_ctx_init(frames.0), "VA-API surfaces")?;

            let mut last = None;
            for profile in PROFILES {
                match open_codec(&frames, w, h, bitrate, profile) {
                    Ok(codec) => {
                        let mut packet = ff::av_packet_alloc();
                        if packet.is_null() {
                            bail!("out of memory");
                        }
                        let packet = Packet(std::mem::replace(&mut packet, ptr::null_mut()));
                        let upload = AvFrame::new()?;
                        (*upload.0).format = ff::AVPixelFormat::AV_PIX_FMT_NV12 as c_int;
                        (*upload.0).width = w;
                        (*upload.0).height = h;
                        check(ff::av_frame_get_buffer(upload.0, 0), "NV12 frame")?;
                        return Ok(Encoder {
                            codec,
                            packet,
                            upload,
                            frames,
                            _device: device_ref,
                            yuv: Yuv::new(usize::from(width), usize::from(height)),
                            pts: 0,
                            force_idr: true,
                            profile,
                        });
                    }
                    Err(e) => {
                        tracing::debug!(profile, "h264_vaapi: {e:#}");
                        last = Some(e);
                    }
                }
            }
            Err(last.unwrap_or_else(|| anyhow::anyhow!("no profile")))
        }
    }

    /// The next frame is an IDR frame (a new client, or a frame got lost).
    pub fn force_intra_frame(&mut self) {
        self.force_idr = true;
    }

    /// Encode `f` (same size as the encoder); returns its Annex B bitstream.
    pub fn encode(&mut self, f: &Frame) -> anyhow::Result<Vec<u8>> {
        self.yuv.fill(f);
        // SAFETY: the upload frame is ours and writable (made so below), sized for the
        // padded picture like `self.yuv`; the hardware frame comes from our pool.
        unsafe {
            check(ff::av_frame_make_writable(self.upload.0), "NV12 frame")?;
            let up = &*self.upload.0;
            let (w, h) = (self.yuv.width, self.yuv.height);
            let ys = usize::try_from(up.linesize[0]).context("stride")?;
            let uvs = usize::try_from(up.linesize[1]).context("stride")?;
            let y = std::slice::from_raw_parts_mut(up.data[0], ys * h);
            let uv = std::slice::from_raw_parts_mut(up.data[1], uvs * h / 2);
            nv12(&self.yuv, y, ys, uv, uvs);
            debug_assert!(w <= ys);

            let hw = AvFrame::new()?;
            check(
                ff::av_hwframe_get_buffer(self.frames.0, hw.0, 0),
                "VA-API surface",
            )?;
            check(
                ff::av_hwframe_transfer_data(hw.0, self.upload.0, 0),
                "uploading the frame",
            )?;
            (*hw.0).pts = self.pts;
            self.pts += 1;
            if std::mem::take(&mut self.force_idr) {
                (*hw.0).pict_type = ff::AVPictureType::AV_PICTURE_TYPE_I;
            }
            check(ff::avcodec_send_frame(self.codec.0, hw.0), "encoding")?;

            let mut out = Vec::new();
            loop {
                let r = ff::avcodec_receive_packet(self.codec.0, self.packet.0);
                if r == ff::AVERROR(libc::EAGAIN) || r == ff::AVERROR_EOF {
                    break;
                }
                check(r, "encoding")?;
                let p = &*self.packet.0;
                out.extend_from_slice(std::slice::from_raw_parts(
                    p.data,
                    usize::try_from(p.size).unwrap_or(0),
                ));
                ff::av_packet_unref(self.packet.0);
            }
            Ok(out)
        }
    }
}

/// Set an encoder option; returns whether FFmpeg took it.
///
/// # Safety
/// `obj` must be an AVOptions-enabled struct (a codec context's `priv_data`).
unsafe fn set_opt(obj: *mut std::ffi::c_void, name: &str, value: &str) -> bool {
    let (n, v) = (
        CString::new(name).expect("no NUL"),
        CString::new(value).expect("no NUL"),
    );
    // SAFETY: per the caller; the strings are NUL-terminated.
    let r = unsafe { ff::av_opt_set(obj, n.as_ptr(), v.as_ptr(), 0) };
    if r < 0 {
        tracing::debug!(name, value, "h264_vaapi option not taken: {}", err(r));
    }
    r >= 0
}

/// # Safety
/// `frames` must be an initialized VA-API frames context of `w` x `h`.
unsafe fn open_codec(
    frames: &BufferRef,
    w: c_int,
    h: c_int,
    bitrate: u32,
    profile: &str,
) -> anyhow::Result<Codec> {
    // SAFETY: as documented on each FFmpeg function; the context is freed by `Codec`.
    unsafe {
        let codec = ff::avcodec_find_encoder_by_name(c"h264_vaapi".as_ptr());
        if codec.is_null() {
            bail!("FFmpeg was built without h264_vaapi");
        }
        let ctx = Codec(ff::avcodec_alloc_context3(codec));
        if ctx.0.is_null() {
            bail!("out of memory");
        }
        let c = &mut *ctx.0;
        c.width = w;
        c.height = h;
        c.time_base = ff::AVRational { num: 1, den: 30 };
        c.framerate = ff::AVRational { num: 30, den: 1 };
        c.pix_fmt = ff::AVPixelFormat::AV_PIX_FMT_VAAPI;
        c.hw_frames_ctx = ff::av_buffer_ref(frames.0);
        if c.hw_frames_ctx.is_null() {
            bail!("out of memory");
        }
        c.bit_rate = i64::from(bitrate);
        c.rc_max_rate = i64::from(bitrate);
        c.rc_buffer_size = c_int::try_from(bitrate).unwrap_or(c_int::MAX);
        c.gop_size = GOP;
        c.max_b_frames = 0;
        // What `Yuv::fill` produces; written into the stream's VUI.
        c.color_range = ff::AVColorRange::AVCOL_RANGE_MPEG;
        c.colorspace = ff::AVColorSpace::AVCOL_SPC_SMPTE170M;
        c.color_primaries = ff::AVColorPrimaries::AVCOL_PRI_SMPTE170M;
        c.color_trc = ff::AVColorTransferCharacteristic::AVCOL_TRC_SMPTE170M;
        let p = c.priv_data;
        if !set_opt(p, "profile", profile) {
            bail!("profile {profile} unknown to FFmpeg");
        }
        // One frame in flight: out as soon as it is in.
        set_opt(p, "async_depth", "1");
        set_opt(p, "rc_mode", "VBR");
        // No access unit delimiters or SEI (FFmpeg's identifier string): only pictures.
        set_opt(p, "aud", "0");
        set_opt(p, "sei", "0");
        check(
            ff::avcodec_open2(ctx.0, codec, ptr::null_mut()),
            "opening h264_vaapi",
        )?;
        Ok(ctx)
    }
}

/// Copy planar I420 into NV12 planes with the given strides.
fn nv12(yuv: &Yuv, y: &mut [u8], ys: usize, uv: &mut [u8], uvs: usize) {
    let (w, h) = (yuv.width, yuv.height);
    for row in 0..h {
        y[row * ys..][..w].copy_from_slice(&yuv.y[row * w..][..w]);
    }
    let cw = w / 2;
    for row in 0..h / 2 {
        let out = &mut uv[row * uvs..][..w];
        let (us, vs) = (&yuv.u[row * cw..][..cw], &yuv.v[row * cw..][..cw]);
        for (i, (u, v)) in us.iter().zip(vs).enumerate() {
            out[2 * i] = *u;
            out[2 * i + 1] = *v;
        }
    }
}

#[cfg(test)]
mod tests {
    use openh264::formats::YUVSource as _;

    use super::*;

    #[test]
    fn nv12_interleaves_chroma_and_honours_strides() {
        let mut yuv = Yuv::new(4, 2);
        yuv.y.copy_from_slice(&[1, 2, 3, 4, 5, 6, 7, 8]);
        yuv.u.copy_from_slice(&[10, 11]);
        yuv.v.copy_from_slice(&[20, 21]);
        let (mut y, mut uv) = (vec![0; 6 * 2], vec![0; 6]);
        nv12(&yuv, &mut y, 6, &mut uv, 6);
        assert_eq!(y, [1, 2, 3, 4, 0, 0, 5, 6, 7, 8, 0, 0]);
        assert_eq!(uv, [10, 20, 11, 21, 0, 0]);
    }

    #[test]
    fn ffmpeg_has_the_encoder() {
        // SAFETY: a lookup by name.
        let codec = unsafe { ff::avcodec_find_encoder_by_name(c"h264_vaapi".as_ptr()) };
        assert!(!codec.is_null(), "FFmpeg was built without h264_vaapi");
    }

    /// Encodes on real hardware and decodes the result with OpenH264. Needs a VA-API
    /// device: `PLSRDP_TEST_VAAPI_DEVICE=/dev/dri/renderD128` (and, outside NixOS,
    /// `LIBVA_DRIVERS_PATH` pointing at Mesa's or Intel's driver). Skipped otherwise.
    #[test]
    fn encodes_decodable_h264_on_the_gpu() {
        let Some(device) = std::env::var_os("PLSRDP_TEST_VAAPI_DEVICE") else {
            eprintln!("PLSRDP_TEST_VAAPI_DEVICE is not set; skipping");
            return;
        };
        let f = crate::gfx::tests::frame(318, 202, 8);
        let mut enc = Encoder::new(Path::new(&device), 318, 202, 5_000_000).unwrap();
        eprintln!("profile {}", enc.profile);
        let mut decoder = openh264::decoder::Decoder::new().unwrap();
        for i in 0..5 {
            if i == 3 {
                enc.force_intra_frame();
            }
            let data = enc.encode(&f).unwrap();
            assert!(!data.is_empty(), "frame {i} produced nothing");
            // Annex B start code; IDR frames (the first, and the forced one) carry SPS.
            assert_eq!(&data[..4], &[0, 0, 0, 1], "frame {i}");
            let has_sps = data
                .windows(5)
                .any(|w| w[..4] == [0, 0, 0, 1] && w[4] & 0x1f == 7);
            assert_eq!(has_sps, i == 0 || i == 3, "frame {i}");
            let out = decoder.decode(&data).unwrap().expect("a decoded picture");
            assert_eq!(out.dimensions(), (318, 202));
            let (ys, _, _) = out.strides();
            let (left, right) = (out.y()[10 * ys + 5], out.y()[10 * ys + 300]);
            assert!(left.abs_diff(crate::gfx::luma(255, 0, 0)) <= 6, "{left}");
            assert!(right.abs_diff(235) <= 6, "{right}");
        }
    }
}
