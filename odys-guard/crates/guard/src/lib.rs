//! The library half of the `guard` binary: the agent-side and operator-side clients and their output,
//! kept apart from the clap wiring so they can be tested directly.

pub mod client;
pub mod kubectl;
pub mod render;
