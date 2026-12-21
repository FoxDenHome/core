//! `ngx_http_foxindex_module`: foxindex's directory listings as an nginx module, configured
//! with directives like autoindex and fancyindex. The listings themselves are
//! foxindex-core's; this is the glue: directives, the content handler, nginx variables.
//!
//! See `foxindex/README.md` for the directives.

use std::ffi::OsStr;
use std::ffi::{c_char, c_void};
use std::mem::offset_of;
use std::os::unix::ffi::OsStrExt;
use std::path::{Path, PathBuf};
use std::ptr::{self, addr_of, addr_of_mut};
use std::sync::Arc;
use std::time::{SystemTime, UNIX_EPOCH};

use foxindex_core::shares::{self, Key, Revocations, View};
use foxindex_core::{Error, Request as Listing, Settings, Template};
use ngx::core::{Buffer, NGX_CONF_ERROR, NGX_CONF_OK, Pool, Status};
use ngx::ffi::{
    NGX_CONF_1MORE, NGX_CONF_FLAG, NGX_CONF_TAKE1, NGX_HTTP_GET, NGX_HTTP_HEAD, NGX_HTTP_LAST,
    NGX_HTTP_LOC_CONF, NGX_HTTP_LOC_CONF_OFFSET, NGX_HTTP_MAIN_CONF, NGX_HTTP_MODULE, NGX_HTTP_POST,
    NGX_HTTP_SRV_CONF, NGX_LOG_EMERG, NGX_LOG_ERR, ngx_array_push, ngx_chain_t, ngx_command_t,
    ngx_conf_full_name, ngx_conf_set_flag_slot, ngx_conf_t, ngx_flag_t, ngx_http_arg,
    ngx_http_complex_value_t, ngx_http_get_indexed_variable, ngx_http_get_variable_index,
    ngx_http_handler_pt, ngx_http_internal_redirect, ngx_http_map_uri_to_path, ngx_http_module_t,
    ngx_http_phases_NGX_HTTP_CONTENT_PHASE, ngx_http_request_t, ngx_http_send_special,
    ngx_http_set_complex_value_slot, ngx_int_t, ngx_module_t, ngx_str_t, ngx_uint_t,
};
use ngx::http::{
    self, HTTPStatus, HttpModule, HttpModuleLocationConf, HttpModuleMainConf, MergeConfigError,
    NgxHttpCoreModule, Request,
};
use ngx::{http_request_handler, ngx_conf_log_error, ngx_log_error, ngx_string};

const NGX_CONF_UNSET: ngx_flag_t = -1;

/// Where directives may appear: everywhere in http, inherited downwards.
const ANY_LEVEL: u32 = NGX_HTTP_MAIN_CONF | NGX_HTTP_SRV_CONF | NGX_HTTP_LOC_CONF;

struct Module;

impl HttpModule for Module {
    fn module() -> &'static ngx_module_t {
        // SAFETY: nginx only reads the module table after it is set up
        unsafe { &*addr_of!(ngx_http_foxindex_module) }
    }

    unsafe extern "C" fn postconfiguration(cf: *mut ngx_conf_t) -> ngx_int_t {
        // SAFETY: nginx calls this with its conf
        let cf = unsafe { &mut *cf };
        let Some(cmcf) = NgxHttpCoreModule::main_conf_mut(cf) else {
            return Status::NGX_ERROR.into();
        };
        // Registered after the index and autoindex modules, so it runs before them: a
        // directory with an index.html is still listed.
        let handlers = &mut cmcf.phases[ngx_http_phases_NGX_HTTP_CONTENT_PHASE as usize].handlers;
        // SAFETY: an array of handler pointers
        let h = unsafe { ngx_array_push(handlers) }.cast::<ngx_http_handler_pt>();
        if h.is_null() {
            return Status::NGX_ERROR.into();
        }
        // SAFETY: just allocated
        unsafe { *h = Some(foxindex_handler) };
        Status::NGX_OK.into()
    }
}

/// A directive that is unset, off or set to a value.
#[derive(Debug, Clone, Default)]
enum Setting<T> {
    #[default]
    Unset,
    Off,
    On(T),
}

impl<T: Clone> Setting<T> {
    fn merge(&mut self, prev: &Self) {
        if matches!(self, Self::Unset) {
            self.clone_from(prev);
        }
    }

    fn value(&self) -> Option<&T> {
        match self {
            Self::On(v) => Some(v),
            _ => None,
        }
    }
}

/// A header or footer template, with the indexes of the nginx variables it uses.
#[derive(Debug)]
struct NgxTemplate {
    template: Template,
    variables: Vec<(String, ngx_uint_t)>,
}

/// The directives of a location (`#[repr(C)]` for nginx's slot setters, which write at an
/// offset).
#[repr(C)]
struct LocConf {
    enable: ngx_flag_t,
    grid: ngx_flag_t,
    share_links: ngx_flag_t,
    share_view: ngx_flag_t,
    base: *mut ngx_http_complex_value_t,
    base_url: *mut ngx_http_complex_value_t,
    title_prefix: *mut ngx_http_complex_value_t,
    header: Setting<Arc<NgxTemplate>>,
    footer: Setting<Arc<NgxTemplate>>,
    ignore: Setting<Vec<String>>,
    thumbs: Setting<String>,
    emu: Setting<String>,
    static_uri: Setting<String>,
    share_key: Setting<Arc<Key>>,
    share_revocations: Setting<Arc<Revocations>>,
    share_files: Setting<String>,
    /// What the merged directives make
    settings: Arc<Settings>,
    /// The same for a share view: no share buttons, no Play links
    share_settings: Arc<Settings>,
    variables: Arc<Vec<(String, ngx_uint_t)>>,
}

impl Default for LocConf {
    fn default() -> Self {
        Self {
            enable: NGX_CONF_UNSET,
            grid: NGX_CONF_UNSET,
            share_links: NGX_CONF_UNSET,
            share_view: NGX_CONF_UNSET,
            base: ptr::null_mut(),
            base_url: ptr::null_mut(),
            title_prefix: ptr::null_mut(),
            header: Setting::Unset,
            footer: Setting::Unset,
            ignore: Setting::Unset,
            thumbs: Setting::Unset,
            emu: Setting::Unset,
            static_uri: Setting::Unset,
            share_key: Setting::Unset,
            share_revocations: Setting::Unset,
            share_files: Setting::Unset,
            settings: Arc::default(),
            share_settings: Arc::default(),
            variables: Arc::default(),
        }
    }
}

fn merge_flag(conf: &mut ngx_flag_t, prev: ngx_flag_t) {
    if *conf == NGX_CONF_UNSET {
        *conf = if prev == NGX_CONF_UNSET { 0 } else { prev };
    }
}

fn merge_ptr<T>(conf: &mut *mut T, prev: *mut T) {
    if conf.is_null() {
        *conf = prev;
    }
}

impl LocConf {
    fn merge_from(&mut self, prev: &Self) -> Result<(), String> {
        merge_flag(&mut self.enable, prev.enable);
        merge_flag(&mut self.grid, prev.grid);
        merge_flag(&mut self.share_links, prev.share_links);
        merge_flag(&mut self.share_view, prev.share_view);
        merge_ptr(&mut self.base, prev.base);
        merge_ptr(&mut self.base_url, prev.base_url);
        merge_ptr(&mut self.title_prefix, prev.title_prefix);
        self.header.merge(&prev.header);
        self.footer.merge(&prev.footer);
        self.ignore.merge(&prev.ignore);
        self.thumbs.merge(&prev.thumbs);
        self.emu.merge(&prev.emu);
        self.static_uri.merge(&prev.static_uri);
        self.share_key.merge(&prev.share_key);
        self.share_revocations.merge(&prev.share_revocations);
        self.share_files.merge(&prev.share_files);

        if (self.share_links == 1 || self.share_view == 1) && self.share_key.value().is_none() {
            return Err("foxindex_share_links and foxindex_share_view need foxindex_share_key".to_owned());
        }

        let defaults = Settings::default();
        let template = |t: &Setting<Arc<NgxTemplate>>, default: Template| {
            t.value().map_or(default, |t| t.template.clone())
        };
        let settings = Settings {
            header: template(&self.header, defaults.header),
            footer: template(&self.footer, defaults.footer),
            ignore: self.ignore.value().cloned().unwrap_or_default(),
            grid: self.grid == 1,
            thumbs: self.thumbs.value().is_some(),
            emu: self.emu.value().cloned(),
            share_links: self.share_links == 1,
            static_uri: self.static_uri.value().cloned().unwrap_or(defaults.static_uri),
        };
        self.share_settings = Arc::new(Settings {
            share_links: false,
            emu: None,
            ..settings.clone()
        });
        self.settings = Arc::new(settings);
        self.variables = Arc::new(
            [&self.header, &self.footer]
                .into_iter()
                .filter_map(Setting::value)
                .flat_map(|t| t.variables.iter().cloned())
                .collect(),
        );
        Ok(())
    }
}

impl http::Merge for LocConf {
    fn merge(&mut self, prev: &Self) -> Result<(), MergeConfigError> {
        self.merge_from(prev).map_err(|_| MergeConfigError::NoValue)
    }
}

/// Merges a location's directives with those around it, failing the config with a message.
unsafe extern "C" fn merge_loc_conf(
    cf: *mut ngx_conf_t,
    prev: *mut c_void,
    conf: *mut c_void,
) -> *mut c_char {
    // SAFETY: both are this module's LocConf
    let (prev, conf) = unsafe { (&*prev.cast::<LocConf>(), &mut *conf.cast::<LocConf>()) };
    match conf.merge_from(prev) {
        Ok(()) => NGX_CONF_OK,
        Err(e) => conf_error(cf, &e),
    }
}

// SAFETY: the module's location conf is a LocConf (create_loc_conf)
unsafe impl HttpModuleLocationConf for Module {
    type LocationConf = LocConf;
}

/// The arguments of the directive being parsed (the name first).
///
/// # Safety
/// `cf` is nginx's conf while it parses a directive.
unsafe fn args<'a>(cf: *mut ngx_conf_t) -> &'a [ngx_str_t] {
    // SAFETY: nginx keeps the arguments of the directive in cf->args
    unsafe { (*(*cf).args).as_slice() }
}

fn arg_str(arg: &ngx_str_t) -> Result<String, String> {
    // SAFETY: an nginx string from the config parser
    arg.to_str()
        .map(str::to_owned)
        .map_err(|_| "is not UTF-8".to_owned())
}

/// Reports `msg` for the directive and fails the config.
fn conf_error(cf: *mut ngx_conf_t, msg: &str) -> *mut c_char {
    ngx_conf_log_error!(NGX_LOG_EMERG, cf, "{}", msg);
    NGX_CONF_ERROR
}

/// The directive's file argument, relative paths from nginx's config prefix.
///
/// # Safety
/// `cf` is nginx's conf while it parses a directive.
unsafe fn full_path(cf: *mut ngx_conf_t) -> Result<PathBuf, String> {
    // SAFETY: called from a directive handler
    let mut name = unsafe { args(cf) }[1];
    // SAFETY: resolves the name in place, allocating from the cycle's pool
    if unsafe { ngx_conf_full_name((*cf).cycle, &raw mut name, 1) } != Status::NGX_OK.into() {
        return Err("cannot resolve the path".to_owned());
    }
    Ok(PathBuf::from(OsStr::from_bytes(bytes(&name))))
}

/// `foxindex_header file;` and `foxindex_footer file;`: reads the template (relative paths
/// are from nginx's config prefix) and looks up the nginx variables it uses.
unsafe fn load_template(cf: *mut ngx_conf_t, slot: &mut Setting<Arc<NgxTemplate>>) -> *mut c_char {
    if !matches!(slot, Setting::Unset) {
        return c"is duplicate".as_ptr().cast_mut();
    }
    // SAFETY: called from a directive handler
    let path = match unsafe { full_path(cf) } {
        Ok(path) => path,
        Err(e) => return conf_error(cf, &e),
    };
    let template = match Template::load(&path) {
        Ok(t) => t,
        Err(e) => return conf_error(cf, &e),
    };
    let mut variables = Vec::new();
    for var in template.nginx_variables() {
        let mut ngx_name = ngx_str_t {
            len: var.len(),
            data: var.as_ptr().cast_mut(),
        };
        // SAFETY: nginx copies the name; registers the variable if it is new
        let index = unsafe { ngx_http_get_variable_index(cf, &raw mut ngx_name) };
        let Ok(index) = ngx_uint_t::try_from(index) else {
            return NGX_CONF_ERROR;
        };
        variables.push((var.to_owned(), index));
    }
    *slot = Setting::On(Arc::new(NgxTemplate { template, variables }));
    NGX_CONF_OK
}

extern "C" fn set_header(cf: *mut ngx_conf_t, _cmd: *mut ngx_command_t, conf: *mut c_void) -> *mut c_char {
    // SAFETY: conf is this module's LocConf
    let conf = unsafe { &mut *conf.cast::<LocConf>() };
    // SAFETY: called by nginx for the directive
    unsafe { load_template(cf, &mut conf.header) }
}

extern "C" fn set_footer(cf: *mut ngx_conf_t, _cmd: *mut ngx_command_t, conf: *mut c_void) -> *mut c_char {
    // SAFETY: conf is this module's LocConf
    let conf = unsafe { &mut *conf.cast::<LocConf>() };
    // SAFETY: called by nginx for the directive
    unsafe { load_template(cf, &mut conf.footer) }
}

/// `foxindex_ignore /path ...;`
extern "C" fn set_ignore(cf: *mut ngx_conf_t, _cmd: *mut ngx_command_t, conf: *mut c_void) -> *mut c_char {
    // SAFETY: conf is this module's LocConf
    let conf = unsafe { &mut *conf.cast::<LocConf>() };
    if !matches!(conf.ignore, Setting::Unset) {
        return c"is duplicate".as_ptr().cast_mut();
    }
    // SAFETY: called by nginx for the directive
    let paths: Result<Vec<String>, String> = unsafe { args(cf) }[1..].iter().map(arg_str).collect();
    match paths {
        Ok(paths) => {
            conf.ignore = Setting::On(paths);
            NGX_CONF_OK
        }
        Err(e) => conf_error(cf, &e),
    }
}

/// A directive that is `off` or a URI: `foxindex_thumbs`, `foxindex_emu`, `foxindex_static`.
fn set_uri(cf: *mut ngx_conf_t, slot: &mut Setting<String>, may_be_off: bool) -> *mut c_char {
    if !matches!(slot, Setting::Unset) {
        return c"is duplicate".as_ptr().cast_mut();
    }
    // SAFETY: called by nginx for the directive
    let value = match arg_str(&unsafe { args(cf) }[1]) {
        Ok(v) => v,
        Err(e) => return conf_error(cf, &e),
    };
    if may_be_off && value == "off" {
        *slot = Setting::Off;
    } else if value.starts_with('/') {
        *slot = Setting::On(value);
    } else {
        return conf_error(cf, &format!("{value:?}: needs a URI (starting with /)"));
    }
    NGX_CONF_OK
}

extern "C" fn set_thumbs(cf: *mut ngx_conf_t, _cmd: *mut ngx_command_t, conf: *mut c_void) -> *mut c_char {
    // SAFETY: conf is this module's LocConf
    set_uri(cf, &mut unsafe { &mut *conf.cast::<LocConf>() }.thumbs, true)
}

extern "C" fn set_emu(cf: *mut ngx_conf_t, _cmd: *mut ngx_command_t, conf: *mut c_void) -> *mut c_char {
    // SAFETY: conf is this module's LocConf
    set_uri(cf, &mut unsafe { &mut *conf.cast::<LocConf>() }.emu, true)
}

/// `foxindex_share_key file;`
extern "C" fn set_share_key(cf: *mut ngx_conf_t, _cmd: *mut ngx_command_t, conf: *mut c_void) -> *mut c_char {
    // SAFETY: conf is this module's LocConf
    let conf = unsafe { &mut *conf.cast::<LocConf>() };
    if !matches!(conf.share_key, Setting::Unset) {
        return c"is duplicate".as_ptr().cast_mut();
    }
    // SAFETY: called by nginx for the directive
    let path = match unsafe { full_path(cf) } {
        Ok(path) => path,
        Err(e) => return conf_error(cf, &e),
    };
    match Key::load(&path) {
        Ok(key) => {
            conf.share_key = Setting::On(Arc::new(key));
            NGX_CONF_OK
        }
        Err(e) => conf_error(cf, &e),
    }
}

/// `foxindex_share_revocations file;` (written by the workers)
extern "C" fn set_share_revocations(
    cf: *mut ngx_conf_t,
    _cmd: *mut ngx_command_t,
    conf: *mut c_void,
) -> *mut c_char {
    // SAFETY: conf is this module's LocConf
    let conf = unsafe { &mut *conf.cast::<LocConf>() };
    if !matches!(conf.share_revocations, Setting::Unset) {
        return c"is duplicate".as_ptr().cast_mut();
    }
    // SAFETY: called by nginx for the directive
    match unsafe { full_path(cf) } {
        Ok(path) => {
            conf.share_revocations = Setting::On(Arc::new(Revocations::new(path)));
            NGX_CONF_OK
        }
        Err(e) => conf_error(cf, &e),
    }
}

extern "C" fn set_share_files(
    cf: *mut ngx_conf_t,
    _cmd: *mut ngx_command_t,
    conf: *mut c_void,
) -> *mut c_char {
    // SAFETY: conf is this module's LocConf
    set_uri(
        cf,
        &mut unsafe { &mut *conf.cast::<LocConf>() }.share_files,
        false,
    )
}

extern "C" fn set_static(cf: *mut ngx_conf_t, _cmd: *mut ngx_command_t, conf: *mut c_void) -> *mut c_char {
    // SAFETY: conf is this module's LocConf
    set_uri(cf, &mut unsafe { &mut *conf.cast::<LocConf>() }.static_uri, false)
}

type SetFn = unsafe extern "C" fn(*mut ngx_conf_t, *mut ngx_command_t, *mut c_void) -> *mut c_char;

const fn command(name: ngx_str_t, args: u32, set: SetFn, offset: usize) -> ngx_command_t {
    ngx_command_t {
        name,
        type_: (ANY_LEVEL | args) as ngx_uint_t,
        set: Some(set),
        conf: NGX_HTTP_LOC_CONF_OFFSET,
        offset,
        post: ptr::null_mut(),
    }
}

static mut COMMANDS: [ngx_command_t; 17] = [
    command(
        ngx_string!("foxindex"),
        NGX_CONF_FLAG,
        ngx_conf_set_flag_slot,
        offset_of!(LocConf, enable),
    ),
    command(
        ngx_string!("foxindex_grid"),
        NGX_CONF_FLAG,
        ngx_conf_set_flag_slot,
        offset_of!(LocConf, grid),
    ),
    command(
        ngx_string!("foxindex_share_links"),
        NGX_CONF_FLAG,
        ngx_conf_set_flag_slot,
        offset_of!(LocConf, share_links),
    ),
    command(ngx_string!("foxindex_header"), NGX_CONF_TAKE1, set_header, 0),
    command(ngx_string!("foxindex_footer"), NGX_CONF_TAKE1, set_footer, 0),
    command(ngx_string!("foxindex_ignore"), NGX_CONF_1MORE, set_ignore, 0),
    command(ngx_string!("foxindex_thumbs"), NGX_CONF_TAKE1, set_thumbs, 0),
    command(ngx_string!("foxindex_emu"), NGX_CONF_TAKE1, set_emu, 0),
    command(ngx_string!("foxindex_static"), NGX_CONF_TAKE1, set_static, 0),
    command(
        ngx_string!("foxindex_base"),
        NGX_CONF_TAKE1,
        ngx_http_set_complex_value_slot,
        offset_of!(LocConf, base),
    ),
    command(
        ngx_string!("foxindex_base_url"),
        NGX_CONF_TAKE1,
        ngx_http_set_complex_value_slot,
        offset_of!(LocConf, base_url),
    ),
    command(
        ngx_string!("foxindex_title_prefix"),
        NGX_CONF_TAKE1,
        ngx_http_set_complex_value_slot,
        offset_of!(LocConf, title_prefix),
    ),
    command(
        ngx_string!("foxindex_share_view"),
        NGX_CONF_FLAG,
        ngx_conf_set_flag_slot,
        offset_of!(LocConf, share_view),
    ),
    command(
        ngx_string!("foxindex_share_key"),
        NGX_CONF_TAKE1,
        set_share_key,
        0,
    ),
    command(
        ngx_string!("foxindex_share_revocations"),
        NGX_CONF_TAKE1,
        set_share_revocations,
        0,
    ),
    command(
        ngx_string!("foxindex_share_files"),
        NGX_CONF_TAKE1,
        set_share_files,
        0,
    ),
    ngx_command_t::empty(),
];

static MODULE_CTX: ngx_http_module_t = ngx_http_module_t {
    preconfiguration: None,
    postconfiguration: Some(Module::postconfiguration),
    create_main_conf: None,
    init_main_conf: None,
    create_srv_conf: None,
    merge_srv_conf: None,
    create_loc_conf: Some(Module::create_loc_conf),
    merge_loc_conf: Some(merge_loc_conf),
};

#[used]
#[unsafe(no_mangle)]
#[allow(non_upper_case_globals)]
pub static mut ngx_http_foxindex_module: ngx_module_t = ngx_module_t {
    ctx: addr_of!(MODULE_CTX).cast_mut().cast(),
    commands: addr_of_mut!(COMMANDS).cast(),
    type_: NGX_HTTP_MODULE as ngx_uint_t,
    ..ngx_module_t::default()
};

fn bytes(s: &ngx_str_t) -> &[u8] {
    if s.len == 0 || s.data.is_null() {
        return &[];
    }
    // SAFETY: an nginx string: len bytes at data
    unsafe { std::slice::from_raw_parts(s.data, s.len) }
}

/// A query argument (as is, not unescaped, like `$arg_<name>`).
fn arg<'a>(r: *mut ngx_http_request_t, name: &str) -> Option<&'a str> {
    let mut value = ngx_str_t::default();
    // SAFETY: looks the argument up in r->args
    let rc = unsafe { ngx_http_arg(r, name.as_ptr().cast_mut(), name.len(), &raw mut value) };
    if rc != Status::NGX_OK.into() {
        return None;
    }
    // SAFETY: points into r->args, which outlives the handler
    std::str::from_utf8(unsafe { std::slice::from_raw_parts(value.data, value.len) }).ok()
}

/// An nginx variable's value.
fn variable(r: *mut ngx_http_request_t, index: ngx_uint_t) -> Option<String> {
    // SAFETY: an index from ngx_http_get_variable_index
    let v = unsafe { ngx_http_get_indexed_variable(r, index) };
    // SAFETY: nginx returns a value or NULL
    let v = unsafe { v.as_ref() }?;
    if v.not_found() != 0 || v.valid() == 0 {
        return None;
    }
    let len = usize::try_from(v.len()).ok()?;
    if len == 0 {
        return Some(String::new());
    }
    // SAFETY: len bytes at data
    Some(String::from_utf8_lossy(unsafe { std::slice::from_raw_parts(v.data, len) }).into_owned())
}

/// A complex value (a directive with variables), or `None` when unset.
fn complex(request: &Request, cv: *mut ngx_http_complex_value_t) -> Option<String> {
    // SAFETY: a complex value compiled by ngx_http_set_complex_value_slot
    let cv = unsafe { cv.as_ref() }?;
    request
        .get_complex_value(cv)
        .map(|v| String::from_utf8_lossy(v.as_bytes()).into_owned())
}

/// The file the request's URI maps to (root or alias), and the length of its root part.
fn mapped_path(r: *mut ngx_http_request_t) -> Option<(Vec<u8>, usize)> {
    let mut path = ngx_str_t::default();
    let mut root: usize = 0;
    // SAFETY: allocates the path from the request's pool
    let last = unsafe { ngx_http_map_uri_to_path(r, &raw mut path, &raw mut root, 0) };
    if last.is_null() {
        return None;
    }
    // SAFETY: last points at the terminating NUL within path
    let len = usize::try_from(unsafe { last.offset_from(path.data) }).ok()?;
    path.len = len;
    Some((bytes(&path).to_vec(), root))
}

fn ngx_str_in(pool: &Pool, s: &[u8]) -> Option<ngx_str_t> {
    if s.is_empty() {
        return Some(ngx_str_t::default());
    }
    let data = pool.alloc_unaligned(s.len()).cast::<u8>();
    if data.is_null() {
        return None;
    }
    // SAFETY: just allocated, s.len() bytes
    unsafe { ptr::copy_nonoverlapping(s.as_ptr(), data, s.len()) };
    Some(ngx_str_t { len: s.len(), data })
}

fn now() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| d.as_secs())
}

/// An internal redirect to `uri` (taken as is: no `?` splitting) with `args`.
fn redirect(request: &mut Request, uri: &[u8], args: &str) -> Status {
    let r: *mut ngx_http_request_t = request.into();
    let pool = request.pool();
    let (Some(mut uri), Some(mut args)) = (ngx_str_in(&pool, uri), ngx_str_in(&pool, args.as_bytes())) else {
        return Status::NGX_ERROR;
    };
    // SAFETY: both strings live in the request's pool
    Status(unsafe { ngx_http_internal_redirect(r, &raw mut uri, &raw mut args) })
}

/// `?thumb=<size>` of the file at `fs_path`: off to the thumbnailer.
fn thumb(request: &mut Request, prefix: &str, emu: bool, size: &str, fs_path: &[u8]) -> Status {
    let r: *mut ngx_http_request_t = request.into();
    // SAFETY: the request's URI
    let uri = bytes(unsafe { &(*r).uri }).to_vec();
    match foxindex_core::thumb_redirect(prefix, size, fs_path, &uri, emu) {
        Some((target, args)) => redirect(request, &target, &args),
        None => HTTPStatus::BAD_REQUEST.into(),
    }
}

/// Sends a whole response.
fn send(
    request: &mut Request,
    status: HTTPStatus,
    content_type: ngx_str_t,
    mime_len: usize,
    body: &[u8],
) -> Status {
    let r: *mut ngx_http_request_t = request.into();
    let rc = request.discard_request_body();
    if rc != Status::NGX_OK {
        return rc;
    }
    // SAFETY: setting the response headers before sending them
    unsafe {
        let headers = &mut (*r).headers_out;
        headers.status = status.into();
        headers.content_type_len = mime_len;
        headers.content_type = content_type;
        headers.content_type_lowcase = ptr::null_mut();
    }
    request.set_content_length_n(body.len());
    let rc = request.send_header();
    if rc == Status::NGX_ERROR || rc.0 > Status::NGX_OK.0 || request.header_only() {
        return rc;
    }
    if body.is_empty() || request.method() == http::Method::HEAD {
        // SAFETY: ends the response without a body
        return Status(unsafe { ngx_http_send_special(r, NGX_HTTP_LAST as ngx_uint_t) });
    }
    let Some(mut buf) = request.pool().create_buffer(body.len()) else {
        return Status::NGX_ERROR;
    };
    let b = buf.as_ngx_buf_mut();
    // SAFETY: a fresh buffer of body.len() bytes
    unsafe {
        ptr::copy_nonoverlapping(body.as_ptr(), (*b).pos, body.len());
        (*b).last = (*b).pos.add(body.len());
    }
    buf.set_last_buf(true);
    buf.set_last_in_chain(true);
    let mut out = ngx_chain_t {
        buf: buf.as_ngx_buf_mut(),
        next: ptr::null_mut(),
    };
    request.output_filter(&mut out)
}

fn send_html(request: &mut Request, body: &str) -> Status {
    send(
        request,
        HTTPStatus::OK,
        ngx_string!("text/html; charset=utf-8"),
        "text/html".len(),
        body.as_bytes(),
    )
}

fn send_json(request: &mut Request, status: u16, body: &str) -> Status {
    let status = HTTPStatus::from_u16(status).unwrap_or(HTTPStatus::INTERNAL_SERVER_ERROR);
    send(
        request,
        status,
        ngx_string!("application/json"),
        "application/json".len(),
        body.as_bytes(),
    )
}

fn send_json_error(request: &mut Request, status: u16, message: &str) -> Status {
    send_json(
        request,
        status,
        &format!(r#"{{"error":{}}}"#, shares::json_string(message)),
    )
}

fn listing_status(request: &Request, dir: &Path, result: Result<String, Error>) -> Result<String, Status> {
    match result {
        Ok(body) => Ok(body),
        Err(Error::NotFound) => Err(HTTPStatus::NOT_FOUND.into()),
        Err(Error::Forbidden) => Err(HTTPStatus::FORBIDDEN.into()),
        Err(Error::BadRequest) => Err(HTTPStatus::BAD_REQUEST.into()),
        Err(Error::Io(e)) => {
            ngx_log_error!(
                NGX_LOG_ERR,
                request.log(),
                "foxindex: listing {}: {}",
                dir.display(),
                e
            );
            Err(HTTPStatus::INTERNAL_SERVER_ERROR.into())
        }
    }
}

/// Renders and sends a listing.
fn list(request: &mut Request, conf: &LocConf, settings: &Settings, listing: &Listing<'_>) -> Status {
    let r: *mut ngx_http_request_t = request.into();
    let variables = Arc::clone(&conf.variables);
    let result = foxindex_core::render(settings, listing, |name| {
        let (_, index) = variables.iter().find(|(n, _)| n == name)?;
        variable(r, *index)
    });
    match listing_status(request, listing.dir, result) {
        Ok(body) => send_html(request, &body),
        Err(status) => status,
    }
}

/// A listing of the directory the URI maps to.
fn list_uri(request: &mut Request, conf: &LocConf) -> Status {
    let r: *mut ngx_http_request_t = request.into();
    let Some((path, root)) = mapped_path(r) else {
        return Status::NGX_ERROR;
    };
    let dir = Path::new(OsStr::from_bytes(&path));
    let base = complex(request, conf.base).map_or_else(
        || PathBuf::from(OsStr::from_bytes(&path[..root.min(path.len())])),
        PathBuf::from,
    );
    let base_url = complex(request, conf.base_url).unwrap_or_else(|| "/".to_owned());
    let title_prefix = complex(request, conf.title_prefix).unwrap_or_default();
    let listing = Listing {
        dir,
        base: &base,
        base_url: &base_url,
        title_prefix: &title_prefix,
        view: arg(r, "view"),
        sort: arg(r, "sort"),
        order: arg(r, "order"),
    };
    let settings = Arc::clone(&conf.settings);
    list(request, conf, &settings, &listing)
}

/// `?mkshare=y`: a share link to the file or directory the URI maps to.
fn create_share(request: &mut Request, key: &Key) -> Status {
    let r: *mut ngx_http_request_t = request.into();
    let Some((mut target, _)) = mapped_path(r) else {
        return Status::NGX_ERROR;
    };
    while target.len() > 1 && target.last() == Some(&b'/') {
        target.pop();
    }
    if target.contains(&0) {
        return send_json_error(request, 400, "Invalid target path");
    }
    let Some(duration) = shares::parse_duration(arg(r, "duration")) else {
        let msg = format!(
            "Invalid duration: must be between 1 and {} seconds",
            shares::MAX_DURATION
        );
        return send_json_error(request, 400, &msg);
    };
    let is_dir = match std::fs::metadata(OsStr::from_bytes(&target)) {
        Ok(meta) if meta.is_dir() => true,
        Ok(meta) if meta.is_file() => false,
        _ => return send_json_error(request, 400, "Can only create shares to files or directories"),
    };
    let mut path_prefix = target.clone();
    if is_dir && path_prefix.last() != Some(&b'/') {
        path_prefix.push(b'/');
    }
    let Ok(iv) = shares::random_iv() else {
        return send_json_error(request, 500, "No randomness");
    };
    let expiry = now() + duration;
    let token = key.seal(&path_prefix, expiry, &iv);
    let url = shares::share_url(&token, &target, is_dir);
    let prefix_str = String::from_utf8_lossy(&path_prefix).into_owned();

    if request.method() == http::Method::POST {
        let body = format!(
            r#"{{"expiry":{expiry},"pathPrefix":{},"url":{}}}"#,
            shares::json_string(&prefix_str),
            shares::json_string(&url)
        );
        return send_json(request, 200, &body);
    }
    if request
        .add_header_out("Share-Expiry", &expiry.to_string())
        .is_none()
        || request.add_header_out("Share-Path-Prefix", &prefix_str).is_none()
        || request.add_header_out("Location", &url).is_none()
    {
        return Status::NGX_ERROR;
    }
    send(
        request,
        HTTPStatus::TEMPORARY_REDIRECT,
        ngx_string!("text/plain"),
        "text/plain".len(),
        b"",
    )
}

/// A request under `/_share/`: anyone with the link gets the share.
fn share_view(request: &mut Request, conf: &LocConf, key: &Key) -> Status {
    let r: *mut ngx_http_request_t = request.into();
    // SAFETY: the request's URI
    let uri = bytes(unsafe { &(*r).uri }).to_vec();
    let Some(rest) = uri.strip_prefix(b"/_share/") else {
        return HTTPStatus::NOT_FOUND.into();
    };
    let revocations = conf.share_revocations.value().map(Arc::clone);
    let thumb_size = arg(r, "thumb").filter(|s| !s.is_empty() && conf.settings.thumbs);
    let revoke = arg(r, "revoke") == Some("y");
    let now = now();
    let view = match shares::plan_view(
        key,
        revocations.as_deref(),
        rest,
        now,
        revoke,
        thumb_size.is_some(),
    ) {
        Ok(view) => view,
        Err(e) => {
            let (status, message) = e.response();
            return send_json_error(request, status, message);
        }
    };
    match view {
        View::Revoke(share) => {
            let Some(revocations) = revocations else {
                return send_json_error(request, 403, "Shares can't be revoked here");
            };
            if let Err(e) = revocations.revoke(&share, now) {
                ngx_log_error!(NGX_LOG_ERR, request.log(), "foxindex: revoking a share: {}", e);
                return send_json_error(request, 500, "Could not revoke the share");
            }
            send_json(request, 200, r#"{"message":"Share revoked"}"#)
        }
        View::File(target) => {
            let mut uri = conf
                .share_files
                .value()
                .map_or("/_jsindex-static/_share", String::as_str)
                .as_bytes()
                .to_vec();
            while uri.last() == Some(&b'/') {
                uri.pop();
            }
            uri.extend_from_slice(&target);
            redirect(request, &uri, "")
        }
        View::Thumb(target) => match (conf.thumbs.value(), thumb_size) {
            (Some(prefix), Some(size)) => {
                let prefix = prefix.clone();
                let size = size.to_owned();
                thumb(request, &prefix, false, &size, &target)
            }
            _ => HTTPStatus::BAD_REQUEST.into(),
        },
        View::Listing {
            dir,
            base,
            base_url,
            title_prefix,
        } => {
            let listing = Listing {
                dir: Path::new(OsStr::from_bytes(&dir)),
                base: Path::new(OsStr::from_bytes(&base)),
                base_url: &base_url,
                title_prefix: &title_prefix,
                view: arg(r, "view"),
                sort: arg(r, "sort"),
                order: arg(r, "order"),
            };
            let settings = Arc::clone(&conf.share_settings);
            list(request, conf, &settings, &listing)
        }
    }
}

http_request_handler!(foxindex_handler, |request: &mut Request| {
    let Some(conf) = Module::location_conf(request) else {
        return Status::NGX_DECLINED;
    };
    let r: *mut ngx_http_request_t = request.into();
    // SAFETY: the request's method and URI
    let (method, uri_is_dir) = unsafe { ((*r).method, bytes(&(*r).uri).ends_with(b"/")) };
    let get_or_head = method & (NGX_HTTP_GET | NGX_HTTP_HEAD) as ngx_uint_t != 0;

    if conf.share_view == 1 {
        let Some(key) = conf.share_key.value().map(Arc::clone) else {
            return Status::NGX_DECLINED;
        };
        if !get_or_head {
            return HTTPStatus::NOT_ALLOWED.into();
        }
        return share_view(request, conf, &key);
    }
    if conf.enable != 1 {
        return Status::NGX_DECLINED;
    }
    if conf.share_links == 1 && arg(r, "mkshare") == Some("y") {
        if let Some(key) = conf.share_key.value().map(Arc::clone) {
            if !get_or_head && method & NGX_HTTP_POST as ngx_uint_t == 0 {
                return HTTPStatus::NOT_ALLOWED.into();
            }
            return create_share(request, &key);
        }
    }
    if !get_or_head {
        return Status::NGX_DECLINED;
    }
    if !uri_is_dir {
        // Files are the static module's, but thumbnails of them come from the thumbnailer
        if let (Some(prefix), Some(size)) = (conf.thumbs.value(), arg(r, "thumb").filter(|s| !s.is_empty())) {
            let Some((path, _)) = mapped_path(r) else {
                return Status::NGX_ERROR;
            };
            return thumb(request, prefix, conf.emu.value().is_some(), size, &path);
        }
        return Status::NGX_DECLINED;
    }
    list_uri(request, conf)
});
