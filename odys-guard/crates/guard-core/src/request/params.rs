//! Params per action (API.md section 6): typed, ranged, defaults filled in, unknown keys refused, every
//! problem collected. Any problem is `invalid_params`, a decision, never an HTTP error.

use super::strict::child;
use super::{DbSessionState, FieldProblem, Params};
use crate::action::ActionName;
use serde_json::{Map, Value, json};
use std::sync::LazyLock;

/// JSON Schema `maxProperties` of `params` (API.md section 16).
const MAX_PARAMS: usize = 16;
/// Kubernetes replica counts are `int32`.
const MAX_REPLICAS: i64 = i32::MAX as i64;
/// The longest grace period a `delete_pod` may ask for: one hour. The value comes from the agent and
/// the action is tier auto by default; without a ceiling a pod could be left `Terminating` for years.
const MAX_GRACE_PERIOD_SECONDS: i64 = 3600;

/// `^[A-Za-z_][A-Za-z0-9_$.-]{0,62}$`, the `database` and `user` identifier of section 6.
static DB_IDENT: LazyLock<Option<regex::Regex>> =
    LazyLock::new(|| regex::Regex::new(r"^[A-Za-z_][A-Za-z0-9_$.\-]{0,62}$").ok());

fn is_db_ident(s: &str) -> bool {
    // Fails closed if the pattern could not be built.
    DB_IDENT.as_ref().is_some_and(|re| re.is_match(s))
}

/// Collects problems under `/params` and marks which keys were read.
struct Reader<'a> {
    map: &'a Map<String, Value>,
    known: Vec<&'static str>,
    problems: Vec<FieldProblem>,
}

impl<'a> Reader<'a> {
    fn new(map: &'a Map<String, Value>) -> Self {
        Reader {
            map,
            known: Vec::new(),
            problems: Vec::new(),
        }
    }

    /// The pointer of a member of `params`. The name is the agent's: a long one is cut, so that a
    /// problem stays small whatever the request holds.
    fn path(key: &str) -> String {
        const MAX_NAME_BYTES: usize = 64;
        if key.len() <= MAX_NAME_BYTES {
            return child("/params", key);
        }
        let mut cut = MAX_NAME_BYTES;
        while !key.is_char_boundary(cut) {
            cut -= 1;
        }
        child("/params", &format!("{}...", &key[..cut]))
    }

    fn problem(&mut self, key: &str, text: impl Into<String>) {
        self.problems.push(FieldProblem::new(Self::path(key), text));
    }

    /// An integer in `[min, max]`. `Ok(None)` when absent; `Err` (problem recorded) when malformed.
    fn int(&mut self, key: &'static str, min: i64, max: i64) -> Result<Option<i64>, ()> {
        self.known.push(key);
        let Some(v) = self.map.get(key) else {
            return Ok(None);
        };
        let n = match v {
            Value::Number(n) if n.is_i64() || n.is_u64() => n.as_i64(),
            Value::Number(_) => {
                self.problem(key, "must be an integer, not a number with a fraction");
                return Err(());
            }
            _ => {
                self.problem(key, "must be an integer");
                return Err(());
            }
        };
        match n {
            Some(n) if n < min => {
                self.problem(key, format!("must be at least {min}"));
                Err(())
            }
            Some(n) if n > max => {
                self.problem(key, format!("must be at most {max}"));
                Err(())
            }
            Some(n) => Ok(Some(n)),
            None => {
                self.problem(key, format!("must be at most {max}"));
                Err(())
            }
        }
    }

    fn required_int(&mut self, key: &'static str, min: i64, max: i64) -> Result<i64, ()> {
        match self.int(key, min, max)? {
            Some(n) => Ok(n),
            None => {
                self.problem(key, "required");
                Err(())
            }
        }
    }

    fn ident(&mut self, key: &'static str) -> Result<Option<String>, ()> {
        self.known.push(key);
        match self.map.get(key) {
            None => Ok(None),
            Some(Value::String(s)) if is_db_ident(s) => Ok(Some(s.clone())),
            Some(Value::String(_)) => {
                self.problem(key, "must match ^[A-Za-z_][A-Za-z0-9_$.-]{0,62}$");
                Err(())
            }
            Some(_) => {
                self.problem(key, "must be a string");
                Err(())
            }
        }
    }

    fn state(&mut self, key: &'static str) -> Result<DbSessionState, ()> {
        self.known.push(key);
        match self.map.get(key) {
            None => Ok(DbSessionState::default()),
            Some(Value::String(s)) => match s.as_str() {
                "idle_in_transaction" => Ok(DbSessionState::IdleInTransaction),
                "idle" => Ok(DbSessionState::Idle),
                "any" => Ok(DbSessionState::Any),
                _ => {
                    self.problem(key, "must be one of idle_in_transaction, idle, any");
                    Err(())
                }
            },
            Some(_) => {
                self.problem(key, "must be a string");
                Err(())
            }
        }
    }

    /// Refuse every key no reader asked for, then return the problems. With more than
    /// [`MAX_PARAMS`] members the one problem that says so stands for all of them: the list of
    /// problems is recorded and kept, so it must not grow with the request.
    fn finish(mut self) -> Vec<FieldProblem> {
        if self.map.len() > MAX_PARAMS {
            return self.problems;
        }
        for k in self.map.keys() {
            if !self.known.contains(&k.as_str()) {
                self.problems
                    .push(FieldProblem::new(Self::path(k), "unknown parameter"));
            }
        }
        self.problems
    }
}

/// Validate `params` (an object) for a known action.
pub(crate) fn validate(
    action: ActionName,
    map: &Map<String, Value>,
) -> Result<Params, Vec<FieldProblem>> {
    let mut r = Reader::new(map);
    let typed = match action {
        ActionName::Restart => Ok(Params::Restart),
        ActionName::Cordon => Ok(Params::Cordon),
        ActionName::Uncordon => Ok(Params::Uncordon),
        ActionName::Status => Ok(Params::Status),
        ActionName::ListPending => Ok(Params::ListPending),
        ActionName::Scale => r
            .required_int("replicas", 0, MAX_REPLICAS)
            .map(|replicas| Params::Scale { replicas }),
        ActionName::Rollback => r
            .int("to_revision", 1, i64::MAX)
            .map(|to_revision| Params::Rollback { to_revision }),
        ActionName::DeletePod => r
            .int("grace_period_seconds", 1, MAX_GRACE_PERIOD_SECONDS)
            .map(|grace_period_seconds| Params::DeletePod {
                grace_period_seconds,
            }),
        ActionName::TerminateDbConnections => {
            let database = r.ident("database");
            let user = r.ident("user");
            let state = r.state("state");
            let min_duration = r.int("min_duration_seconds", 0, i64::MAX);
            let max_connections = r.int("max_connections", 1, i64::MAX);
            match (database, user, state, min_duration, max_connections) {
                (Ok(database), Ok(user), Ok(state), Ok(min), Ok(max)) => {
                    Ok(Params::TerminateDbConnections {
                        database,
                        user,
                        state,
                        min_duration_seconds: min.unwrap_or(60),
                        max_connections: max.unwrap_or(20),
                    })
                }
                _ => Err(()),
            }
        }
    };
    if map.len() > MAX_PARAMS {
        r.problems.push(FieldProblem::new(
            "/params",
            format!("more than {MAX_PARAMS} parameters"),
        ));
    }
    let problems = r.finish();
    match typed {
        Ok(p) if problems.is_empty() => Ok(p),
        _ => Err(problems),
    }
}

impl DbSessionState {
    pub fn as_str(self) -> &'static str {
        match self {
            DbSessionState::IdleInTransaction => "idle_in_transaction",
            DbSessionState::Idle => "idle",
            DbSessionState::Any => "any",
        }
    }
}

pub(crate) fn to_json(p: &Params) -> Value {
    let mut m = Map::new();
    match p {
        Params::Restart
        | Params::Cordon
        | Params::Uncordon
        | Params::Status
        | Params::ListPending => {}
        Params::Scale { replicas } => {
            m.insert("replicas".into(), json!(replicas));
        }
        Params::Rollback { to_revision } => {
            if let Some(r) = to_revision {
                m.insert("to_revision".into(), json!(r));
            }
        }
        Params::DeletePod {
            grace_period_seconds,
        } => {
            if let Some(g) = grace_period_seconds {
                m.insert("grace_period_seconds".into(), json!(g));
            }
        }
        Params::TerminateDbConnections {
            database,
            user,
            state,
            min_duration_seconds,
            max_connections,
        } => {
            if let Some(d) = database {
                m.insert("database".into(), json!(d));
            }
            if let Some(u) = user {
                m.insert("user".into(), json!(u));
            }
            m.insert("state".into(), json!(state.as_str()));
            m.insert("min_duration_seconds".into(), json!(min_duration_seconds));
            m.insert("max_connections".into(), json!(max_connections));
        }
    }
    Value::Object(m)
}
