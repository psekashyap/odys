//! The Guard server: the engine that drives the kernel (log, lock, cluster, anchor, watcher), and the
//! interfaces in front of it: the agent HTTP API and MCP endpoint, the admin API with the local approval
//! page, authentication, and the outbound notifier.
//!
//! The interfaces talk to the engine only through the [`api::GuardApi`] trait, so they can be tested
//! with a mock and the engine without HTTP.

pub mod admin;
pub mod api;
pub mod auth;
pub mod config;
pub mod engine;
pub mod http_api;
pub mod mcp;
pub mod notifier;
pub mod page;
pub mod serve;
