//! Params per action (API.md section 6): every parameter, its range and default; unknown keys refused;
//! every problem collected (`invalid_params`, section 8); `Params::to_json`.
#![allow(clippy::unwrap_used)]

mod request_common;

use guard_core::request::{DbSessionState, Params};
use request_common::*;
use serde_json::{Value, json};

fn scale(p: Value) -> Value {
    request("scale", Some(deployment("checkout")), p)
}
fn rollback(p: Value) -> Value {
    request("rollback", Some(deployment("checkout")), p)
}
fn delete_pod(p: Value) -> Value {
    request("delete_pod", Some(pod("checkout-7d9f")), p)
}
fn tdc(p: Value) -> Value {
    request("terminate_db_connections", Some(pod("pg-0")), p)
}

// ---- actions without params ----

#[test]
fn actions_without_params_refuse_any_key() {
    for (a, t) in [
        ("restart", Some(deployment("x"))),
        ("cordon", Some(node("n1"))),
        ("uncordon", Some(node("n1"))),
        ("status", Some(deployment("x"))),
        ("list_pending", None),
    ] {
        let p = params_err(&request(a, t.clone(), json!({ "force": true })));
        assert!(names(&p, "/params/force"), "{a}: {p:?}");
        assert!(
            params_ok(&request(a, t, json!({}))).to_json() == json!({}),
            "{a}"
        );
    }
}

#[test]
fn no_param_actions_map_to_their_variants() {
    assert_eq!(params_ok(&restart()), Params::Restart);
    assert_eq!(
        params_ok(&request("cordon", Some(node("n")), json!({}))),
        Params::Cordon
    );
    assert_eq!(
        params_ok(&request("uncordon", Some(node("n")), json!({}))),
        Params::Uncordon
    );
    assert_eq!(
        params_ok(&request("status", Some(pod("p")), json!({}))),
        Params::Status
    );
    assert_eq!(
        params_ok(&request("list_pending", None, json!({}))),
        Params::ListPending
    );
}

// ---- scale ----

#[test]
fn scale_replicas_required() {
    assert!(names(&params_err(&scale(json!({}))), "/params/replicas"));
}

#[test]
fn scale_replicas_range() {
    assert_eq!(
        params_ok(&scale(json!({ "replicas": 0 }))),
        Params::Scale { replicas: 0 }
    );
    assert_eq!(
        params_ok(&scale(json!({ "replicas": 2147483647 }))),
        Params::Scale {
            replicas: 2147483647
        }
    );
    for bad in [
        json!(-1),
        json!(2147483648_i64),
        json!(i64::MIN),
        json!(u64::MAX),
    ] {
        assert!(
            names(
                &params_err(&scale(json!({ "replicas": bad }))),
                "/params/replicas"
            ),
            "{bad}"
        );
    }
}

#[test]
fn scale_replicas_must_be_an_integer_not_a_float_string_or_null() {
    for bad in [
        json!(3.0),
        json!(2.5),
        json!("3"),
        json!(null),
        json!(true),
        json!([3]),
    ] {
        assert!(
            names(
                &params_err(&scale(json!({ "replicas": bad }))),
                "/params/replicas"
            ),
            "{bad}"
        );
    }
    // A fraction that reached the parser as text is still not an integer.
    let body = parse(
        &scale(json!({}))
            .to_string()
            .replace("\"params\":{}", "\"params\":{\"replicas\":1e1}"),
    )
    .unwrap();
    assert!(names(&params_err(&body), "/params/replicas"));
}

#[test]
fn scale_unknown_param_refused() {
    let p = params_err(&scale(json!({ "replicas": 3, "min": 1 })));
    assert!(names(&p, "/params/min"));
}

#[test]
fn scale_to_json() {
    assert_eq!(
        params_ok(&scale(json!({ "replicas": 4 }))).to_json(),
        json!({ "replicas": 4 })
    );
}

// ---- rollback ----

#[test]
fn rollback_to_revision_optional_and_at_least_one() {
    assert_eq!(
        params_ok(&rollback(json!({}))),
        Params::Rollback { to_revision: None }
    );
    assert_eq!(params_ok(&rollback(json!({}))).to_json(), json!({}));
    assert_eq!(
        params_ok(&rollback(json!({ "to_revision": 1 }))),
        Params::Rollback {
            to_revision: Some(1)
        }
    );
    for bad in [json!(0), json!(-3), json!(1.5), json!("6"), json!(null)] {
        assert!(
            names(
                &params_err(&rollback(json!({ "to_revision": bad }))),
                "/params/to_revision"
            ),
            "{bad}"
        );
    }
    assert!(names(
        &params_err(&rollback(json!({ "revision": 3 }))),
        "/params/revision"
    ));
}

// ---- delete_pod ----

#[test]
fn delete_pod_grace_period_optional_and_at_least_one() {
    assert_eq!(
        params_ok(&delete_pod(json!({}))),
        Params::DeletePod {
            grace_period_seconds: None
        }
    );
    assert_eq!(
        params_ok(&delete_pod(json!({ "grace_period_seconds": 30 }))).to_json(),
        json!({ "grace_period_seconds": 30 })
    );
    // 0 is a force delete and is not expressible.
    for bad in [json!(0), json!(-1), json!(0.5), json!("30")] {
        assert!(
            names(
                &params_err(&delete_pod(json!({ "grace_period_seconds": bad }))),
                "/params/grace_period_seconds"
            ),
            "{bad}"
        );
    }
    assert!(names(
        &params_err(&delete_pod(json!({ "force": true }))),
        "/params/force"
    ));
}

// ---- terminate_db_connections ----

#[test]
fn terminate_db_connections_defaults() {
    let p = params_ok(&tdc(json!({})));
    assert_eq!(
        p,
        Params::TerminateDbConnections {
            database: None,
            user: None,
            state: DbSessionState::IdleInTransaction,
            min_duration_seconds: 60,
            max_connections: 20,
        }
    );
    assert_eq!(
        p.to_json(),
        json!({ "state": "idle_in_transaction", "min_duration_seconds": 60, "max_connections": 20 })
    );
}

#[test]
fn terminate_db_connections_all_params() {
    let p = params_ok(&tdc(json!({
        "database": "shop_db", "user": "app$1", "state": "any",
        "min_duration_seconds": 0, "max_connections": 1
    })));
    assert_eq!(
        p.to_json(),
        json!({ "database": "shop_db", "user": "app$1", "state": "any",
                "min_duration_seconds": 0, "max_connections": 1 })
    );
    assert_eq!(
        params_ok(&tdc(json!({ "state": "idle" }))),
        Params::TerminateDbConnections {
            database: None,
            user: None,
            state: DbSessionState::Idle,
            min_duration_seconds: 60,
            max_connections: 20,
        }
    );
}

#[test]
fn terminate_db_connections_identifiers() {
    let long = format!("a{}", "b".repeat(63));
    for field in ["database", "user"] {
        for good in ["a", "_x", "Shop.DB-1", "a$b"] {
            params_ok(&tdc(json!({ field: good })));
        }
        for bad in [
            "",
            "1db",
            "db; DROP TABLE x",
            "db'",
            "d b",
            "dé",
            "-x",
            long.as_str(),
        ] {
            let p = params_err(&tdc(json!({ field: bad })));
            assert!(names(&p, &format!("/params/{field}")), "{field} {bad:?}");
        }
        assert!(names(
            &params_err(&tdc(json!({ field: 5 }))),
            &format!("/params/{field}")
        ));
    }
}

#[test]
fn terminate_db_connections_state_enum() {
    for bad in [json!("active"), json!("IDLE"), json!(""), json!(1)] {
        assert!(
            names(&params_err(&tdc(json!({ "state": bad }))), "/params/state"),
            "{bad}"
        );
    }
}

#[test]
fn terminate_db_connections_ranges() {
    assert!(names(
        &params_err(&tdc(json!({ "min_duration_seconds": -1 }))),
        "/params/min_duration_seconds"
    ));
    assert!(names(
        &params_err(&tdc(json!({ "max_connections": 0 }))),
        "/params/max_connections"
    ));
    assert!(names(
        &params_err(&tdc(json!({ "max_connections": 2.0 }))),
        "/params/max_connections"
    ));
}

#[test]
fn every_param_problem_is_collected() {
    let p = params_err(&tdc(json!({
        "database": "1x", "user": "", "state": "busy",
        "min_duration_seconds": -5, "max_connections": 0, "query": "select 1"
    })));
    for f in [
        "/params/database",
        "/params/user",
        "/params/state",
        "/params/min_duration_seconds",
        "/params/max_connections",
        "/params/query",
    ] {
        assert!(names(&p, f), "{f}: {p:?}");
    }
}

#[test]
fn more_than_16_params_is_invalid_params() {
    let mut m = serde_json::Map::new();
    for i in 0..17 {
        m.insert(format!("k{i}"), json!(i));
    }
    let p = params_err(&scale(Value::Object(m)));
    assert!(names(&p, "/params"));
}

#[test]
fn invalid_params_do_not_make_the_request_an_http_error() {
    let r = ok(&scale(json!({ "replicas": "many" })));
    assert!(r.params.is_err());
    assert_eq!(r.raw_params, json!({ "replicas": "many" }));
}
