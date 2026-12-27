//! Minimal safe wrapper over the Linux-PAM application API.
//!
//! Only what the helper needs: one conversation that answers password prompts, plus
//! the authenticate / account / session / credential calls and the PAM environment.

#![allow(dead_code)] // plsrdp-guard only authenticates

use std::{
    ffi::{CStr, CString, c_char, c_int, c_void},
    ptr,
};

use zeroize::Zeroizing;

#[allow(non_camel_case_types)]
enum pam_handle_t {}

#[repr(C)]
struct PamMessage {
    msg_style: c_int,
    msg: *const c_char,
}

#[repr(C)]
struct PamResponse {
    resp: *mut c_char,
    resp_retcode: c_int,
}

type ConvFn =
    unsafe extern "C" fn(c_int, *mut *const PamMessage, *mut *mut PamResponse, *mut c_void) -> c_int;

#[repr(C)]
struct PamConv {
    conv: ConvFn,
    appdata_ptr: *mut c_void,
}

unsafe extern "C" {
    fn pam_start(
        service: *const c_char,
        user: *const c_char,
        conv: *const PamConv,
        pamh: *mut *mut pam_handle_t,
    ) -> c_int;
    fn pam_end(pamh: *mut pam_handle_t, status: c_int) -> c_int;
    fn pam_authenticate(pamh: *mut pam_handle_t, flags: c_int) -> c_int;
    fn pam_acct_mgmt(pamh: *mut pam_handle_t, flags: c_int) -> c_int;
    fn pam_setcred(pamh: *mut pam_handle_t, flags: c_int) -> c_int;
    fn pam_open_session(pamh: *mut pam_handle_t, flags: c_int) -> c_int;
    fn pam_close_session(pamh: *mut pam_handle_t, flags: c_int) -> c_int;
    fn pam_set_item(pamh: *mut pam_handle_t, item_type: c_int, item: *const c_void) -> c_int;
    fn pam_putenv(pamh: *mut pam_handle_t, name_value: *const c_char) -> c_int;
    fn pam_getenv(pamh: *mut pam_handle_t, name: *const c_char) -> *const c_char;
    fn pam_getenvlist(pamh: *mut pam_handle_t) -> *mut *mut c_char;
    fn pam_strerror(pamh: *mut pam_handle_t, errnum: c_int) -> *const c_char;
}

pub const PAM_SUCCESS: c_int = 0;
pub const PAM_PERM_DENIED: c_int = 6;
pub const PAM_AUTH_ERR: c_int = 7;
pub const PAM_CRED_INSUFFICIENT: c_int = 8;
pub const PAM_AUTHINFO_UNAVAIL: c_int = 9;
pub const PAM_USER_UNKNOWN: c_int = 10;
pub const PAM_MAXTRIES: c_int = 11;
pub const PAM_NEW_AUTHTOK_REQD: c_int = 12;
pub const PAM_ACCT_EXPIRED: c_int = 13;
const PAM_BUF_ERR: c_int = 5;
const PAM_CONV_ERR: c_int = 19;

const PAM_PROMPT_ECHO_OFF: c_int = 1;
const PAM_PROMPT_ECHO_ON: c_int = 2;
const PAM_ERROR_MSG: c_int = 3;
const PAM_TEXT_INFO: c_int = 4;

const PAM_TTY: c_int = 3;
const PAM_RHOST: c_int = 4;

const PAM_SILENT: c_int = 0x8000;
const PAM_DISALLOW_NULL_AUTHTOK: c_int = 0x0001;
const PAM_ESTABLISH_CRED: c_int = 0x0002;
const PAM_DELETE_CRED: c_int = 0x0004;

/// A PAM call failed with this return code.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct PamError(pub c_int);

struct ConvData {
    username: CString,
    password: Zeroizing<Vec<u8>>, // NUL-terminated
}

/// Copy `src` (NUL-terminated) into malloc'd memory that PAM will free.
unsafe fn malloc_cstr(src: &[u8]) -> *mut c_char {
    // SAFETY: allocating and copying `src.len()` bytes into a fresh buffer of that size.
    unsafe {
        let p = libc::malloc(src.len()) as *mut u8;
        if !p.is_null() {
            ptr::copy_nonoverlapping(src.as_ptr(), p, src.len());
        }
        p as *mut c_char
    }
}

unsafe extern "C" fn conversation(
    num_msg: c_int,
    msg: *mut *const PamMessage,
    resp: *mut *mut PamResponse,
    appdata: *mut c_void,
) -> c_int {
    if num_msg <= 0 || num_msg > 32 || msg.is_null() || resp.is_null() || appdata.is_null() {
        return PAM_CONV_ERR;
    }
    let n = num_msg as usize;
    // SAFETY: PAM passes the `ConvData` we registered in `Pam::start`, which outlives the handle.
    let data = unsafe { &*(appdata as *const ConvData) };
    // SAFETY: calloc of n responses; PAM takes ownership and frees each `resp` and the array.
    let replies = unsafe { libc::calloc(n, std::mem::size_of::<PamResponse>()) } as *mut PamResponse;
    if replies.is_null() {
        return PAM_BUF_ERR;
    }
    for i in 0..n {
        // Linux-PAM passes `msg` as an array of pointers.
        // SAFETY: PAM guarantees `num_msg` valid message pointers.
        let m = unsafe { &**msg.add(i) };
        let answer: Option<&[u8]> = match m.msg_style {
            PAM_PROMPT_ECHO_OFF => Some(&data.password),
            PAM_PROMPT_ECHO_ON => Some(data.username.as_bytes_with_nul()),
            PAM_ERROR_MSG | PAM_TEXT_INFO => None,
            _ => {
                // SAFETY: freeing what we allocated so far, then the array itself.
                unsafe { free_replies(replies, i) };
                return PAM_CONV_ERR;
            }
        };
        if let Some(a) = answer {
            // SAFETY: `replies` has n entries; `a` is NUL-terminated.
            unsafe {
                let r = malloc_cstr(a);
                if r.is_null() {
                    free_replies(replies, i);
                    return PAM_BUF_ERR;
                }
                (*replies.add(i)).resp = r;
            }
        }
    }
    // SAFETY: `resp` is a valid out-pointer supplied by PAM.
    unsafe { *resp = replies };
    PAM_SUCCESS
}

/// Free the first `filled` replies (wiping any secrets) and the array.
unsafe fn free_replies(replies: *mut PamResponse, filled: usize) {
    for j in 0..filled {
        // SAFETY: entries below `filled` were initialised by us (or are NULL from calloc).
        unsafe {
            let r = (*replies.add(j)).resp;
            if !r.is_null() {
                let len = libc::strlen(r);
                ptr::write_bytes(r, 0, len);
                libc::free(r as *mut c_void);
            }
        }
    }
    // SAFETY: allocated by calloc in `conversation`.
    unsafe { libc::free(replies as *mut c_void) };
}

/// An open PAM transaction. `pam_end` runs on drop.
pub struct Pam {
    handle: *mut pam_handle_t,
    last: c_int,
    // Boxed so the pointers handed to PAM stay valid for the lifetime of the handle.
    _conv: Box<PamConv>,
    data: Box<ConvData>,
}

impl Pam {
    pub fn start(service: &str, username: &str, password: &str) -> Result<Pam, PamError> {
        let service = CString::new(service).map_err(|_| PamError(PAM_BUF_ERR))?;
        let username = CString::new(username).map_err(|_| PamError(PAM_BUF_ERR))?;
        let mut pw = Zeroizing::new(Vec::with_capacity(password.len() + 1));
        pw.extend_from_slice(password.as_bytes());
        pw.push(0);
        let mut data = Box::new(ConvData {
            username,
            password: pw,
        });
        let conv = Box::new(PamConv {
            conv: conversation,
            appdata_ptr: &mut *data as *mut ConvData as *mut c_void,
        });
        let mut handle = ptr::null_mut();
        // SAFETY: all pointers are valid NUL-terminated strings / live boxes.
        let rc = unsafe { pam_start(service.as_ptr(), data.username.as_ptr(), &*conv, &mut handle) };
        if rc != PAM_SUCCESS || handle.is_null() {
            return Err(PamError(rc));
        }
        Ok(Pam {
            handle,
            last: PAM_SUCCESS,
            _conv: conv,
            data,
        })
    }

    fn check(&mut self, rc: c_int) -> Result<(), PamError> {
        self.last = rc;
        if rc == PAM_SUCCESS {
            Ok(())
        } else {
            Err(PamError(rc))
        }
    }

    pub fn set_rhost(&mut self, rhost: &str) -> Result<(), PamError> {
        let v = CString::new(rhost).map_err(|_| PamError(PAM_BUF_ERR))?;
        // SAFETY: PAM copies the item.
        let rc = unsafe { pam_set_item(self.handle, PAM_RHOST, v.as_ptr() as *const c_void) };
        self.check(rc)
    }

    /// Forget the remote host (a session on the seat is a local one once handed back).
    pub fn clear_rhost(&mut self) -> Result<(), PamError> {
        // SAFETY: NULL unsets the item.
        let rc = unsafe { pam_set_item(self.handle, PAM_RHOST, ptr::null()) };
        self.check(rc)
    }

    pub fn set_tty(&mut self, tty: &str) -> Result<(), PamError> {
        let v = CString::new(tty).map_err(|_| PamError(PAM_BUF_ERR))?;
        // SAFETY: PAM copies the item.
        let rc = unsafe { pam_set_item(self.handle, PAM_TTY, v.as_ptr() as *const c_void) };
        self.check(rc)
    }

    pub fn putenv(&mut self, name: &str, value: &str) -> Result<(), PamError> {
        let v = CString::new(format!("{name}={value}")).map_err(|_| PamError(PAM_BUF_ERR))?;
        // SAFETY: PAM copies the string.
        let rc = unsafe { pam_putenv(self.handle, v.as_ptr()) };
        self.check(rc)
    }

    pub fn getenv(&self, name: &str) -> Option<String> {
        let n = CString::new(name).ok()?;
        // SAFETY: the returned pointer is owned by PAM and valid until the env changes.
        let p = unsafe { pam_getenv(self.handle, n.as_ptr()) };
        if p.is_null() {
            return None;
        }
        // SAFETY: non-null NUL-terminated string from PAM.
        Some(unsafe { CStr::from_ptr(p) }.to_string_lossy().into_owned())
    }

    /// The PAM environment as `NAME=value` strings.
    pub fn envlist(&self) -> Vec<CString> {
        // SAFETY: pam_getenvlist returns a malloc'd NULL-terminated array of malloc'd strings we must free.
        unsafe {
            let list = pam_getenvlist(self.handle);
            let mut out = Vec::new();
            if list.is_null() {
                return out;
            }
            let mut i = 0;
            loop {
                let p = *list.add(i);
                if p.is_null() {
                    break;
                }
                out.push(CStr::from_ptr(p).to_owned());
                libc::free(p as *mut c_void);
                i += 1;
            }
            libc::free(list as *mut c_void);
            out
        }
    }

    /// `pam_authenticate` followed by `pam_acct_mgmt`. Wipes the stored password afterwards.
    pub fn authenticate(&mut self) -> Result<(), PamError> {
        // SAFETY: valid handle.
        let rc = unsafe { pam_authenticate(self.handle, PAM_SILENT | PAM_DISALLOW_NULL_AUTHTOK) };
        self.data.password.iter_mut().for_each(|b| *b = 0);
        self.check(rc)?;
        self.account()
    }

    /// `pam_acct_mgmt`: whether the account may be used now (not expired, no nologin). On its
    /// own for users who proved who they are without PAM, like sshd's public key logins.
    pub fn account(&mut self) -> Result<(), PamError> {
        // SAFETY: valid handle.
        let rc = unsafe { pam_acct_mgmt(self.handle, PAM_SILENT | PAM_DISALLOW_NULL_AUTHTOK) };
        self.check(rc)
    }

    /// `pam_open_session` then `pam_setcred(ESTABLISH)`, the order util-linux `login` uses.
    pub fn open_session(&mut self) -> Result<(), PamError> {
        // SAFETY: valid handle.
        let rc = unsafe { pam_open_session(self.handle, PAM_SILENT) };
        self.check(rc)?;
        // SAFETY: valid handle.
        let rc = unsafe { pam_setcred(self.handle, PAM_ESTABLISH_CRED | PAM_SILENT) };
        if let Err(e) = self.check(rc) {
            // SAFETY: valid handle; undo the session we just opened.
            unsafe { pam_close_session(self.handle, PAM_SILENT) };
            return Err(e);
        }
        Ok(())
    }

    /// `pam_setcred(DELETE)` then `pam_close_session`. Errors are reported but both steps always run.
    pub fn close_session(&mut self) -> Result<(), PamError> {
        // SAFETY: valid handle.
        let a = unsafe { pam_setcred(self.handle, PAM_DELETE_CRED | PAM_SILENT) };
        // SAFETY: valid handle.
        let b = unsafe { pam_close_session(self.handle, PAM_SILENT) };
        self.check(if b != PAM_SUCCESS { b } else { a })
    }

    pub fn strerror(&self, e: PamError) -> String {
        // SAFETY: pam_strerror returns a static string.
        let p = unsafe { pam_strerror(self.handle, e.0) };
        if p.is_null() {
            return format!("PAM error {}", e.0);
        }
        // SAFETY: non-null static NUL-terminated string.
        unsafe { CStr::from_ptr(p) }.to_string_lossy().into_owned()
    }
}

impl Drop for Pam {
    fn drop(&mut self) {
        // SAFETY: handle came from pam_start and is ended exactly once.
        unsafe { pam_end(self.handle, self.last) };
    }
}
