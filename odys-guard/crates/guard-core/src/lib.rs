//! ODYS Guard kernel (DESIGN.md section 4).
//!
//! Everything that decides anything is here, as pure functions of their inputs: the policy and its
//! validation, request validation and the action hash, the live preconditions and the health and verdict
//! judgements over cluster snapshots, the mutation plans, and the kernel state machine. No I/O, no async,
//! no clock: the shell passes `now` and every fact read from the cluster.

pub mod action;
pub mod health;
pub mod kernel;
pub mod mutation;
pub mod policy;
pub mod preconditions;
pub mod principal;
pub mod reason;
pub mod request;
pub mod resource;
pub mod snapshot;
pub mod verdict;

pub use guard_audit::{Dur, UnixMillis};

/// Guard's version, recorded in `genesis` and `startup` and sent in the User-Agent.
pub const GUARD_VERSION: &str = env!("CARGO_PKG_VERSION");
