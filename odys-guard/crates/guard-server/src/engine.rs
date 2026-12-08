//! The engine: the shell around the kernel. Owns the log writer, the single action lock, the cluster and
//! the anchor; carries out the write order record → fsync → anchor → effect; runs the outcome watcher
//! and start-up recovery. Implements [`crate::api::GuardApi`].
