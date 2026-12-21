//! foxindex's directory listings, without nginx: what the module (foxindex-module) renders
//! and how, so it can be tested on its own.

pub mod encode;
pub mod format;
pub mod listing;
pub mod roms;
pub mod shares;
pub mod sorting;
pub mod template;

pub use listing::{Entry, Error, Request, Settings, render, thumb_redirect};
pub use template::Template;
