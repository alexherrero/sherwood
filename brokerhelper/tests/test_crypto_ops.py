"""The crypto order operations, against the fake library.

Every broker answer here is a made-up record in the crypto API's shape (the
fields the pinned library, robin-stocks 3.4.0, reads and documents). Each
test also checks how many times the fake was asked, because a call that
changes something at the broker must be made exactly once and never repeated.
"""

import json

import pytest

import fakes
from brokerhelper import brokerfile
from brokerhelper.library import BrokerAuthError, BrokerCallError, client_ref
from brokerhelper.ops import CRYPTO_STATES, STATES, Broker, broker_ops
from brokerhelper.server import handle

CRYPTO_OPS = ("crypto_place", "crypto_cancel", "crypto_lookup")


@pytest.fixture
def data_dir(tmp_path):
    brokerfile.write(tmp_path, fakes.saved_session())
    return tmp_path


@pytest.fixture
def lib():
    return fakes.FakeLibrary()


def call(lib, data_dir, op, args=None):
    broker = Broker(library=lib, data_dir=data_dir, now=lambda: fakes.NOW)
    request = {"id": "1", "op": op}
    if args is not None:
        request["args"] = args
    reply = json.loads(handle(json.dumps(request).encode(), broker_ops(broker)))
    assert reply["id"] == "1"
    assert_no_float(reply)
    return reply


def assert_no_float(value):
    if isinstance(value, dict):
        for v in value.values():
            assert_no_float(v)
    elif isinstance(value, list):
        for v in value:
            assert_no_float(v)
    else:
        assert not isinstance(value, float), value


def result_of(reply):
    assert reply["ok"] is True, reply
    return reply["result"]


def error_of(reply):
    assert reply["ok"] is False, reply
    return reply["error"]["code"], reply["error"]["message"]


def names(lib):
    return [c[0] for c in lib.calls]


def sent(lib):
    return [c[1] for c in lib.calls if c[0] == "place_crypto_order"]


BUY = {"ref": fakes.KEY_4, "symbol": "ZZX", "side": "buy", "type": "day_limit_buy", "quantity": "0.0015", "price": "123.45"}
SELL = dict(BUY, side="sell", type="limit_sell", quantity="2", price="130")


# --- crypto_place -----------------------------------------------------------------


def test_a_limit_buy_is_sent_once_as_order_crypto_builds_it(lib, data_dir):
    result = result_of(call(lib, data_dir, "crypto_place", BUY))
    assert sent(lib) == [
        {
            "account_id": fakes.CRYPTO_ACCOUNT_ID,
            "currency_pair_id": fakes.pair_id(1),
            "price": "123.45",
            "quantity": "0.0015",
            "ref_id": client_ref(fakes.KEY_4),
            "side": "buy",
            "time_in_force": "gtc",
            "type": "limit",
        }
    ]
    assert names(lib) == ["crypto_accounts", "currency_pairs", "crypto_order_by_ref", "place_crypto_order"]
    assert result == {
        "ref": fakes.KEY_4,
        "client_ref": client_ref(fakes.KEY_4),
        "broker_id": fakes.crypto_order_id(104),
        "status": "accepted",
        "filled": "0",
        "fill_price": None,
        "detail": "",
    }


def test_a_limit_sell_is_sent_as_a_limit_sell(lib, data_dir):
    result_of(call(lib, data_dir, "crypto_place", SELL))
    [payload] = sent(lib)
    assert (payload["side"], payload["type"], payload["time_in_force"]) == ("sell", "limit", "gtc")
    assert (payload["quantity"], payload["price"]) == ("2", "130")


def test_amounts_go_out_exactly_with_no_trailing_zeros(lib, data_dir):
    result_of(call(lib, data_dir, "crypto_place", dict(BUY, quantity="0.00123400", price="0.0100")))
    [payload] = sent(lib)
    assert (payload["quantity"], payload["price"]) == ("0.001234", "0.01")
    assert all(isinstance(v, str) for v in payload.values())


def test_a_retried_place_finds_the_order_and_does_not_send_again(lib, data_dir):
    first = result_of(call(lib, data_dir, "crypto_place", BUY))
    lib.calls.clear()
    second = result_of(call(lib, data_dir, "crypto_place", BUY))
    assert second == first
    assert names(lib) == ["crypto_accounts", "currency_pairs", "crypto_order_by_ref"]
    assert sent(lib) == []


def test_a_retry_after_the_order_filled_answers_the_fill_without_sending(lib, data_dir):
    lib.crypto_orders_data.append(
        fakes.crypto_order(9, "filled", client_ref(fakes.KEY_4), filled="0.0015", average_price="123.4")
    )
    result = result_of(call(lib, data_dir, "crypto_place", BUY))
    assert (result["status"], result["filled"], result["fill_price"]) == ("filled", "0.0015", "123.4")
    assert sent(lib) == []


def test_a_retry_finds_the_order_even_if_the_coin_can_no_longer_be_traded(lib, data_dir):
    result_of(call(lib, data_dir, "crypto_place", BUY))
    lib.currency_pairs_data[0]["tradability"] = "untradable"
    result = result_of(call(lib, data_dir, "crypto_place", BUY))
    assert result["status"] == "accepted" and result["broker_id"] is not None
    assert len(sent(lib)) == 1


@pytest.mark.parametrize("change", [{"side": "sell"}, {"currency_pair_id": fakes.pair_id(2)}])
def test_a_different_order_under_the_same_ref_is_refused_without_sending(lib, data_dir, change):
    lib.crypto_orders_data.append(dict(fakes.crypto_order(9, "confirmed", client_ref(fakes.KEY_4)), **change))
    code, message = error_of(call(lib, data_dir, "crypto_place", BUY))
    assert code == "bad_request"
    assert "different order" in message
    assert sent(lib) == []


@pytest.mark.parametrize(
    "change,detail",
    [
        ({"quantity": "0.0000015"}, "the quantity is not on the coin's quantity increment"),
        ({"price": "123.456"}, "the price is not on the coin's price increment"),
        ({"quantity": "0.000009"}, "the quantity is below the coin's smallest order"),
        ({"quantity": "50.000001"}, "the quantity is above the coin's largest order"),
        ({"symbol": "ZZY"}, "the broker says this coin cannot be traded"),
        ({"symbol": "ZZV"}, "the broker lists no USD pair for this coin"),
        ({"symbol": "ZZW"}, "the broker lists no USD pair for this coin"),
    ],
)
def test_an_order_off_the_pair_is_rejected_without_sending(lib, data_dir, change, detail):
    args = dict(BUY, **change)
    result = result_of(call(lib, data_dir, "crypto_place", args))
    assert result == {
        "ref": fakes.KEY_4,
        "client_ref": client_ref(fakes.KEY_4),
        "broker_id": None,
        "status": "rejected",
        "filled": "0",
        "fill_price": None,
        "detail": detail,
    }
    assert sent(lib) == []
    assert "place_crypto_order" not in names(lib)


def test_a_display_only_pair_cannot_be_traded(lib, data_dir):
    lib.currency_pairs_data[0]["display_only"] = True
    result = result_of(call(lib, data_dir, "crypto_place", BUY))
    assert (result["status"], result["detail"]) == ("rejected", "the broker says this coin cannot be traded")
    assert sent(lib) == []


def test_the_smallest_order_and_the_largest_order_are_allowed(lib, data_dir):
    result_of(call(lib, data_dir, "crypto_place", dict(BUY, quantity="0.00001")))
    result_of(call(lib, data_dir, "crypto_place", dict(BUY, ref="5" * 64, quantity="50")))
    assert [p["quantity"] for p in sent(lib)] == ["0.00001", "50"]


def test_a_pair_with_no_largest_order_takes_any_size(lib, data_dir):
    lib.currency_pairs_data[0]["max_order_size"] = None
    result_of(call(lib, data_dir, "crypto_place", dict(BUY, quantity="5000")))
    assert len(sent(lib)) == 1


@pytest.mark.parametrize(
    "change,why",
    [
        ({"type": "stop"}, "limit orders only"),
        ({"type": "sell_at_open", "side": "sell"}, "limit orders only"),
        ({"type": "market"}, "limit orders only"),
        ({"type": "limit"}, "limit orders only"),
        ({"extended_hours": True}, "does not take extended_hours"),
        ({"extended_hours": False}, "does not take extended_hours"),
        ({"side": "sell"}, "must be a buy"),
        ({"type": "limit_sell"}, "must be a sell"),
        ({"symbol": "CRYPTO:ZZX"}, "coin code"),
        ({"symbol": "zzx"}, "coin code"),
        ({"symbol": "ZZX-USD"}, "coin code"),
        ({"quantity": "0"}, "more than zero"),
        ({"quantity": "-1"}, "more than zero"),
        ({"quantity": "abc"}, "not a decimal"),
        ({"price": None}, "decimal string"),
        ({"price": "NaN"}, "more than zero"),
        ({"ref": "has space"}, "ref must be"),
    ],
)
def test_a_malformed_order_is_refused_before_anything_is_asked(lib, data_dir, change, why):
    code, message = error_of(call(lib, data_dir, "crypto_place", dict(BUY, **change)))
    assert code == "bad_request"
    assert why in message
    assert lib.calls == []


@pytest.mark.parametrize("missing", ["ref", "symbol", "side", "type", "quantity", "price"])
def test_every_argument_is_needed(lib, data_dir, missing):
    args = {k: v for k, v in BUY.items() if k != missing}
    code, message = error_of(call(lib, data_dir, "crypto_place", args))
    assert code == "bad_request" and missing in message
    assert lib.calls == []


@pytest.mark.parametrize(
    "change",
    [
        {"min_order_quantity_increment": "0"},
        {"min_order_price_increment": "-0.01"},
        {"min_order_size": "abc"},
        {"min_order_quantity_increment": 0.000001},
        {"id": "not-a-uuid"},
        {"max_order_size": "0"},
    ],
)
def test_a_malformed_pair_is_a_bad_reply_and_nothing_is_sent(lib, data_dir, change):
    lib.currency_pairs_data[0].update(change)
    code, _ = error_of(call(lib, data_dir, "crypto_place", BUY))
    assert code == "bad_broker_reply"
    assert sent(lib) == []


def test_a_pair_listed_twice_is_a_bad_reply(lib, data_dir):
    lib.currency_pairs_data.append(fakes.currency_pair(5, "ZZX"))
    code, _ = error_of(call(lib, data_dir, "crypto_place", BUY))
    assert code == "bad_broker_reply"
    assert sent(lib) == []


@pytest.mark.parametrize("accounts", [[], [fakes.crypto_account(), fakes.crypto_account("x")], ["x"], [{}]])
def test_not_exactly_one_crypto_account_is_a_bad_reply(lib, data_dir, accounts):
    lib.crypto_accounts_data = accounts
    code, _ = error_of(call(lib, data_dir, "crypto_place", BUY))
    assert code == "bad_broker_reply"
    assert sent(lib) == []


@pytest.mark.parametrize(
    "change",
    [
        {"ref_id": client_ref(fakes.KEY_1)},
        {"account_id": "0000000a-0000-4000-8000-000000000099"},
        {"state": "mystery"},
        {"cumulative_quantity": 0.0},
        {"id": "x"},
    ],
)
def test_a_malformed_answer_to_a_place_is_a_bad_reply_after_one_send(lib, data_dir, change):
    lib.crypto_place_reply = dict(fakes.crypto_order(7, "unconfirmed", client_ref(fakes.KEY_4)), **change)
    code, _ = error_of(call(lib, data_dir, "crypto_place", BUY))
    assert code == "bad_broker_reply"
    assert len(sent(lib)) == 1


@pytest.mark.parametrize("step", ["crypto_accounts", "currency_pairs", "crypto_order_by_ref", "place_crypto_order"])
@pytest.mark.parametrize(
    "failure,code",
    [
        (BrokerAuthError("refused"), "login_needed"),
        (BrokerCallError("the request failed with Timeout"), "broker_error"),
        (BrokerCallError("the broker answered HTTP 400"), "broker_error"),
        (RuntimeError("boom"), "internal"),
    ],
)
def test_every_failure_of_a_crypto_place_has_its_code_and_is_not_retried(lib, data_dir, step, failure, code):
    lib.fail[step] = failure
    got, message = error_of(call(lib, data_dir, "crypto_place", BUY))
    assert got == code
    assert message.startswith("crypto_place")
    assert "boom" not in message
    assert names(lib).count(step) == 1
    assert names(lib).count("place_crypto_order") == (1 if step == "place_crypto_order" else 0)


# --- Every crypto op needs a live session ---------------------------------------

OP_ARGS = {"crypto_place": BUY, "crypto_cancel": {"ref": fakes.KEY_1}, "crypto_lookup": {"ref": fakes.KEY_1}}


@pytest.mark.parametrize("op", CRYPTO_OPS)
def test_no_login_is_login_needed_without_asking_the_broker(tmp_path, lib, op):
    code, _ = error_of(call(lib, tmp_path, op, OP_ARGS[op]))
    assert code == "login_needed"
    assert lib.calls == []


@pytest.mark.parametrize("op", CRYPTO_OPS)
def test_a_refused_session_is_login_needed(tmp_path, lib, op):
    brokerfile.write(tmp_path, fakes.saved_session(access_token="stale-token"))
    code, _ = error_of(call(lib, tmp_path, op, OP_ARGS[op]))
    assert code == "login_needed"
    assert "place_crypto_order" not in names(lib) and "cancel_crypto_order" not in names(lib)


# --- crypto_lookup ------------------------------------------------------------------


def test_lookup_finds_a_crypto_order_by_its_reference(lib, data_dir):
    result = result_of(call(lib, data_dir, "crypto_lookup", {"ref": fakes.KEY_2}))
    assert result == {
        "ref": fakes.KEY_2,
        "client_ref": client_ref(fakes.KEY_2),
        "broker_id": fakes.crypto_order_id(2),
        "status": "partially_filled",
        "filled": "0.2",
        "fill_price": "130.12",
        "detail": "",
    }
    assert lib.calls == [("crypto_order_by_ref", client_ref(fakes.KEY_2))]


def test_lookup_of_an_order_the_broker_does_not_list_is_order_not_found(lib, data_dir):
    code, message = error_of(call(lib, data_dir, "crypto_lookup", {"ref": "f" * 64}))
    assert code == "order_not_found"
    assert message == "crypto_lookup: the broker lists no order with this reference"


def test_a_stock_order_is_not_found_by_crypto_lookup(lib, data_dir):
    # KEY_3's stock order is filled; its crypto order is cancelled. Each op
    # reads only its own order list.
    lib.crypto_orders_data = []
    code, _ = error_of(call(lib, data_dir, "crypto_lookup", {"ref": fakes.KEY_3}))
    assert code == "order_not_found"
    assert "order_by_ref" not in names(lib)


@pytest.mark.parametrize("state,status", sorted(CRYPTO_STATES.items()))
def test_every_crypto_state_maps_to_an_adapter_status(lib, data_dir, state, status):
    lib.crypto_orders_data = [fakes.crypto_order(1, state, client_ref(fakes.KEY_1))]
    assert result_of(call(lib, data_dir, "crypto_lookup", {"ref": fakes.KEY_1}))["status"] == status


def test_the_crypto_states_are_the_stock_states_plus_the_crypto_spelling_of_cancelled():
    assert CRYPTO_STATES == dict(STATES, canceled="cancelled")
    assert set(CRYPTO_STATES.values()) == {"accepted", "partially_filled", "filled", "cancelled", "rejected", "expired"}


def test_an_unknown_crypto_state_is_a_bad_reply(lib, data_dir):
    lib.crypto_orders_data = [fakes.crypto_order(1, "mystery", client_ref(fakes.KEY_1))]
    code, _ = error_of(call(lib, data_dir, "crypto_lookup", {"ref": fakes.KEY_1}))
    assert code == "bad_broker_reply"


def test_a_filled_crypto_order_carries_its_average_price(lib, data_dir):
    lib.crypto_orders_data = [
        fakes.crypto_order(1, "filled", client_ref(fakes.KEY_1), filled="0.001000000000000000",
                           average_price="122.990000000000000000")
    ]
    result = result_of(call(lib, data_dir, "crypto_lookup", {"ref": fakes.KEY_1}))
    assert (result["status"], result["filled"], result["fill_price"]) == ("filled", "0.001", "122.99")


def test_an_unfilled_crypto_order_has_no_fill_price_whatever_the_broker_says(lib, data_dir):
    lib.crypto_orders_data = [fakes.crypto_order(1, "confirmed", client_ref(fakes.KEY_1), average_price="1.00")]
    assert result_of(call(lib, data_dir, "crypto_lookup", {"ref": fakes.KEY_1}))["fill_price"] is None


def test_a_record_with_another_reference_is_a_bad_reply(lib, data_dir):
    class Liar(fakes.FakeLibrary):
        def crypto_order_by_ref(self, session, ref):
            super().crypto_order_by_ref(session, ref)
            return fakes.crypto_order(1, "confirmed", client_ref(fakes.KEY_2))

    lib = Liar()
    code, _ = error_of(call(lib, data_dir, "crypto_lookup", {"ref": fakes.KEY_1}))
    assert code == "bad_broker_reply"


@pytest.mark.parametrize("op", ["crypto_lookup", "crypto_cancel"])
@pytest.mark.parametrize("args", [{}, {"ref": fakes.KEY_1, "symbol": "ZZX"}, {"ref": 7}])
def test_crypto_lookup_and_cancel_need_exactly_a_ref(lib, data_dir, op, args):
    code, _ = error_of(call(lib, data_dir, op, args))
    assert code == "bad_request"
    assert lib.calls == []


# --- crypto_cancel ------------------------------------------------------------------


def test_cancel_of_an_open_crypto_order_asks_the_broker_once(lib, data_dir):
    result = result_of(call(lib, data_dir, "crypto_cancel", {"ref": fakes.KEY_1}))
    assert lib.calls == [
        ("crypto_order_by_ref", client_ref(fakes.KEY_1)),
        ("cancel_crypto_order", fakes.crypto_order_id(1)),
    ]
    assert result == {
        "ref": fakes.KEY_1,
        "client_ref": client_ref(fakes.KEY_1),
        "broker_id": fakes.crypto_order_id(1),
        "status": "cancelled",
        "filled": "0",
        "fill_price": None,
        "detail": "",
    }


def test_cancelling_a_partly_filled_crypto_order_keeps_the_amount_filled(lib, data_dir):
    result = result_of(call(lib, data_dir, "crypto_cancel", {"ref": fakes.KEY_2}))
    assert (result["status"], result["filled"], result["fill_price"]) == ("cancelled", "0.2", "130.12")
    assert names(lib).count("cancel_crypto_order") == 1


@pytest.mark.parametrize("state", ["filled", "canceled", "cancelled", "rejected", "failed", "expired"])
def test_a_finished_crypto_order_is_not_sent_a_cancel(lib, data_dir, state):
    lib.crypto_orders_data = [fakes.crypto_order(1, state, client_ref(fakes.KEY_1))]
    result = result_of(call(lib, data_dir, "crypto_cancel", {"ref": fakes.KEY_1}))
    assert result["status"] == CRYPTO_STATES[state]
    assert "cancel_crypto_order" not in names(lib)


def test_an_open_order_without_a_cancel_url_is_not_sent_a_cancel(lib, data_dir):
    lib.crypto_orders_data = [dict(fakes.crypto_order(1, "confirmed", client_ref(fakes.KEY_1)), cancel_url=None)]
    result = result_of(call(lib, data_dir, "crypto_cancel", {"ref": fakes.KEY_1}))
    assert result["status"] == "accepted"
    assert "cancel_crypto_order" not in names(lib)


@pytest.mark.parametrize("record", [{"cancel_url": 7}, "drop"])
def test_a_missing_or_odd_cancel_url_is_a_bad_reply_and_nothing_is_sent(lib, data_dir, record):
    order = fakes.crypto_order(1, "confirmed", client_ref(fakes.KEY_1))
    if record == "drop":
        del order["cancel_url"]
    else:
        order.update(record)
    lib.crypto_orders_data = [order]
    code, _ = error_of(call(lib, data_dir, "crypto_cancel", {"ref": fakes.KEY_1}))
    assert code == "bad_broker_reply"
    assert "cancel_crypto_order" not in names(lib)


def test_a_cancel_of_an_order_the_broker_does_not_list_is_order_not_found(lib, data_dir):
    code, _ = error_of(call(lib, data_dir, "crypto_cancel", {"ref": "f" * 64}))
    assert code == "order_not_found"
    assert "cancel_crypto_order" not in names(lib)


@pytest.mark.parametrize(
    "failure,code",
    [
        (BrokerAuthError("refused"), "login_needed"),
        (BrokerCallError("the request failed with Timeout"), "broker_error"),
        (BrokerCallError("the broker answered HTTP 400"), "broker_error"),
    ],
)
def test_every_failure_of_a_crypto_cancel_has_its_code_and_is_not_retried(lib, data_dir, failure, code):
    lib.fail["cancel_crypto_order"] = failure
    got, message = error_of(call(lib, data_dir, "crypto_cancel", {"ref": fakes.KEY_1}))
    assert got == code
    assert message.startswith("crypto_cancel")
    assert names(lib).count("cancel_crypto_order") == 1
