use std::io::{Read, Write};

use serde::{Serialize, de::DeserializeOwned};
#[cfg(feature = "tokio")]
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};

#[derive(Debug, thiserror::Error)]
pub enum FrameError {
    #[error("i/o error: {0}")]
    Io(#[from] std::io::Error),
    #[error("frame of {len} bytes exceeds limit of {limit}")]
    TooLarge { len: usize, limit: usize },
    #[error("malformed message: {0}")]
    Decode(#[from] postcard::Error),
}

fn encode<T: Serialize>(msg: &T, limit: usize) -> Result<(zeroize::Zeroizing<Vec<u8>>, [u8; 4]), FrameError> {
    let buf = zeroize::Zeroizing::new(postcard::to_stdvec(msg)?);
    if buf.len() > limit {
        return Err(FrameError::TooLarge {
            len: buf.len(),
            limit,
        });
    }
    let len = u32::try_from(buf.len()).map_err(|_| FrameError::TooLarge {
        len: buf.len(),
        limit,
    })?;
    Ok((buf, len.to_le_bytes()))
}

fn check_len(len: [u8; 4], limit: usize) -> Result<usize, FrameError> {
    let len = u32::from_le_bytes(len) as usize;
    if len > limit {
        return Err(FrameError::TooLarge { len, limit });
    }
    Ok(len)
}

/// Blocking variant of [`write_frame`], for the single-threaded helper.
pub fn write_frame_sync<W: Write, T: Serialize>(w: &mut W, msg: &T, limit: usize) -> Result<(), FrameError> {
    let (buf, len) = encode(msg, limit)?;
    w.write_all(&len)?;
    w.write_all(&buf)?;
    w.flush()?;
    Ok(())
}

/// Blocking variant of [`read_frame`]. Returns `Ok(None)` on clean EOF before a frame starts.
pub fn read_frame_sync<R: Read, T: DeserializeOwned>(
    r: &mut R,
    limit: usize,
) -> Result<Option<T>, FrameError> {
    let mut len = [0u8; 4];
    match r.read_exact(&mut len) {
        Ok(()) => {}
        Err(e) if e.kind() == std::io::ErrorKind::UnexpectedEof => return Ok(None),
        Err(e) => return Err(e.into()),
    }
    let len = check_len(len, limit)?;
    let mut buf = zeroize::Zeroizing::new(vec![0u8; len]);
    r.read_exact(&mut buf)?;
    Ok(Some(postcard::from_bytes(&buf)?))
}

/// Encode `msg` and write it as one frame. Fails without writing if the encoding exceeds `limit`.
#[cfg(feature = "tokio")]
pub async fn write_frame<W, T>(w: &mut W, msg: &T, limit: usize) -> Result<(), FrameError>
where
    W: AsyncWrite + Unpin,
    T: Serialize,
{
    let buf = postcard::to_stdvec(msg)?;
    if buf.len() > limit {
        return Err(FrameError::TooLarge {
            len: buf.len(),
            limit,
        });
    }
    let len = u32::try_from(buf.len()).map_err(|_| FrameError::TooLarge {
        len: buf.len(),
        limit,
    })?;
    w.write_all(&len.to_le_bytes()).await?;
    w.write_all(&buf).await?;
    w.flush().await?;
    Ok(())
}

/// Read one frame and decode it. Returns `Ok(None)` on clean EOF before a frame starts.
#[cfg(feature = "tokio")]
pub async fn read_frame<R, T>(r: &mut R, limit: usize) -> Result<Option<T>, FrameError>
where
    R: AsyncRead + Unpin,
    T: DeserializeOwned,
{
    let mut len = [0u8; 4];
    match r.read_exact(&mut len).await {
        Ok(_) => {}
        Err(e) if e.kind() == std::io::ErrorKind::UnexpectedEof => return Ok(None),
        Err(e) => return Err(e.into()),
    }
    let len = check_len(len, limit)?;
    let mut buf = zeroize::Zeroizing::new(vec![0u8; len]);
    r.read_exact(&mut buf).await?;
    Ok(Some(postcard::from_bytes(&buf)?))
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde::Deserialize;

    #[derive(Debug, PartialEq, Serialize, Deserialize)]
    struct Msg {
        a: u32,
        b: String,
    }

    #[tokio::test]
    async fn roundtrip() {
        let (mut a, mut b) = tokio::io::duplex(1024);
        let m = Msg { a: 7, b: "hi".into() };
        write_frame(&mut a, &m, 64).await.unwrap();
        let got: Msg = read_frame(&mut b, 64).await.unwrap().unwrap();
        assert_eq!(got, m);
    }

    #[tokio::test]
    async fn clean_eof_is_none() {
        let (a, mut b) = tokio::io::duplex(64);
        drop(a);
        let got: Option<Msg> = read_frame(&mut b, 64).await.unwrap();
        assert!(got.is_none());
    }

    #[tokio::test]
    async fn oversized_write_rejected() {
        let (mut a, _b) = tokio::io::duplex(1024);
        let m = Msg {
            a: 1,
            b: "x".repeat(100),
        };
        assert!(matches!(
            write_frame(&mut a, &m, 16).await,
            Err(FrameError::TooLarge { .. })
        ));
    }

    #[tokio::test]
    async fn oversized_read_rejected_before_alloc() {
        let (mut a, mut b) = tokio::io::duplex(64);
        a.write_all(&u32::MAX.to_le_bytes()).await.unwrap();
        let r: Result<Option<Msg>, _> = read_frame(&mut b, 1024).await;
        assert!(matches!(r, Err(FrameError::TooLarge { len, .. }) if len == u32::MAX as usize));
    }

    #[tokio::test]
    async fn truncated_frame_is_error() {
        let (mut a, mut b) = tokio::io::duplex(64);
        a.write_all(&10u32.to_le_bytes()).await.unwrap();
        a.write_all(&[1, 2, 3]).await.unwrap();
        drop(a);
        let r: Result<Option<Msg>, _> = read_frame(&mut b, 1024).await;
        assert!(matches!(r, Err(FrameError::Io(_))));
    }

    #[test]
    fn sync_roundtrip_and_limits() {
        let m = Msg {
            a: 9,
            b: "sync".into(),
        };
        let mut buf = Vec::new();
        write_frame_sync(&mut buf, &m, 64).unwrap();
        let got: Msg = read_frame_sync(&mut buf.as_slice(), 64).unwrap().unwrap();
        assert_eq!(got, m);
        let none: Option<Msg> = read_frame_sync(&mut [].as_slice(), 64).unwrap();
        assert!(none.is_none());
        let huge = u32::MAX.to_le_bytes();
        let r: Result<Option<Msg>, _> = read_frame_sync(&mut huge.as_slice(), 64);
        assert!(matches!(r, Err(FrameError::TooLarge { .. })));
    }

    #[tokio::test]
    async fn garbage_is_decode_error() {
        let (mut a, mut b) = tokio::io::duplex(64);
        a.write_all(&2u32.to_le_bytes()).await.unwrap();
        a.write_all(&[0xff, 0xff]).await.unwrap();
        let r: Result<Option<Msg>, _> = read_frame(&mut b, 1024).await;
        assert!(matches!(r, Err(FrameError::Decode(_))));
    }
}
