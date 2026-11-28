"""Writes one JSON line for every event the Python modules can build, as their publishers would send it.

usage: dump_events.py OUTPUT MODULE=PATH_TO_events.py ...

Used by tests/event_contract_test.go. Every function named event_* is called, so a new one is covered without
changes here. Each events.py is loaded on its own, so the modules' dependencies need not be installed.
"""
import importlib.util
import inspect
import json
import sys
from dataclasses import asdict

# Arguments that decide an event's status: every value the calling code can pass.
VALUES = {
    ("event_search_iteration", "verdict"): ["sufficient", "insufficient", "uncertain"],  # evaluator.QualityVerdict
    ("event_response_verified", "status"): ["PASSED", "WARNING", "CRITICAL"],  # verifier._determine_status
    ("event_quality_estimated", "status"): ["acceptable", "warning", "critical"],  # quality.py
    ("event_drift_checked", "drift_detected"): [True, False],
}
BY_TYPE = {"str": "x", "int": 1, "float": 0.5, "bool": True, "list[str]": ["x"], "Optional[str]": None}


def load(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    sys.modules[name] = module  # dataclasses look their module up
    spec.loader.exec_module(module)
    return module


def argument(function, parameter):
    if parameter.name == "token_id":
        return "HT-0001"
    if parameter.default is not parameter.empty:
        return parameter.default
    if parameter.annotation not in BY_TYPE:
        sys.exit(f"{function}: no sample value for {parameter.name}: {parameter.annotation}")
    return BY_TYPE[parameter.annotation]


def main(output, modules):
    unused = set(VALUES)
    with open(output, "w") as out:
        for spec in modules:
            name, path = spec.split("=", 1)
            events = load(f"{name}_events", path)
            builders = [(n, f) for n, f in inspect.getmembers(events, inspect.isfunction) if n.startswith("event_")]
            if not builders:
                sys.exit(f"{name}: no event constructors found in {path}")
            for function, build in builders:
                context = events.TraceContext(trace_id=f"contract-{name}", tenant_id="tenant-a", user_id="user-1")
                first, *parameters = inspect.signature(build).parameters.values()
                arguments = {p.name: argument(function, p) for p in parameters}
                varied = [(p.name, VALUES[function, p.name]) for p in parameters if (function, p.name) in VALUES]
                calls = [arguments]
                for key, values in varied:
                    unused.discard((function, key))
                    calls = [dict(call, **{key: value}) for call in calls for value in values]
                for call in calls:
                    out.write(json.dumps(asdict(build(context, **call))) + "\n")
    if unused:
        sys.exit(f"VALUES names arguments that no module has any more: {sorted(unused)}")


if __name__ == "__main__":
    main(sys.argv[1], sys.argv[2:])
