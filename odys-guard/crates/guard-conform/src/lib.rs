//! `guard audit conform`: replay a Guard audit log and check every record against the kernel's rules
//! (DESIGN.md section 12.1).
//!
//! This crate is a second implementation of those rules. It depends on the record format
//! (`guard-audit`: the envelope, the hash of a record, the file layout, the time types) and on
//! nothing else of Guard: it never calls the kernel in `guard-core`, reads every payload with its own
//! structs ([`wire`]) and keeps its own small state ([`check`]). A bug of the same shape in both the
//! kernel and this checker would still go unseen; the checker is evidence, not proof.
//!
//! [`check_records`] replays records already in memory; [`check_path`] reads a state directory (the
//! `audit-NNNNNN.jsonl` files, in order) or one log file. [`Rule::describe`] states each rule.

mod bucket;
mod check;
mod policy;
mod read;
mod report;
mod rule;
mod wire;

pub use check::check_records;
pub use read::{ReadError, check_path};
pub use report::{NotCheckable, Report, Violation};
pub use rule::Rule;
