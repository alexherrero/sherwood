"""The operations the helper offers.

Each operation takes the request's ``args`` object and returns the reply's
``result`` object, or raises HelperError with a typed code. An operation runs
exactly once per request: the helper never retries one, whatever goes wrong.

The helper offers ``ping``; the reads ``holdings``, ``cash``, ``account``,
``dividends``, ``lookup``, ``open_orders`` and ``crypto_lookup``; and the
calls that change something at the broker, ``place`` and ``cancel`` for
stocks and ``crypto_place`` and ``crypto_cancel`` for coins. A test holds the
list to exactly these twelve. Every order the Go side sends here has already passed
its risk check; the helper checks only that the request is well formed (and,
for a coin, that it fits the broker's currency pair), and sends each order or
cancellation to the broker exactly once. A failure is answered with its
code and never retried: the Go side treats every error as a broker error and
halts trading.

Every money amount and share count goes back as a decimal string, written
without an exponent and without trailing zeros (``"10"``, not
``"10.00000000"``), so the value is exact and the Go side's parsers accept it.
Error messages never quote a value from the broker or from broker.yaml.
"""

from __future__ import annotations

import os
import re
from contextlib import contextmanager
from dataclasses import dataclass
from datetime import datetime, timezone
from decimal import Decimal, InvalidOperation, localcontext
from pathlib import Path
from typing import Any, Callable, Dict, Iterator
from zoneinfo import ZoneInfo

from . import __version__, brokerfile
from .library import (
    INSTRUMENTS_URL,
    BrokerAuthError,
    BrokerCallError,
    Library,
    RobinStocks,
    Session,
    account_url,
    client_ref,
)
from .protocol import ErrorCode, HelperError

Handler = Callable[[Dict[str, Any]], Dict[str, Any]]

# The broker's calendar: a position's opening date is its date in New York.
# Loaded on first use, so a missing time-zone database cannot stop ping.
EASTERN = "America/New_York"

DEFAULT_DATA_DIR = "/data"

LOGIN_AGAIN = "run `python3 -m brokerhelper login` on the NAS"


def ping(args: dict[str, Any]) -> dict[str, Any]:
    """Answer that the helper is alive, with its version and process id."""
    if args:
        raise HelperError(ErrorCode.BAD_REQUEST, "ping takes no arguments")
    return {"version": __version__, "pid": os.getpid()}


def _utcnow() -> datetime:
    return datetime.now(timezone.utc)


def _timestamp(t: datetime) -> str:
    return t.astimezone(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


class BadReply(Exception):
    """The broker's answer was not in the expected shape. Names a field only."""


def _field(record: dict[str, Any], key: str) -> Any:
    if not isinstance(record, dict) or key not in record:
        raise BadReply(f"{key} is missing")
    return record[key]


def _string(record: dict[str, Any], key: str) -> str:
    value = _field(record, key)
    if not isinstance(value, str) or not value:
        raise BadReply(f"{key} is not a non-empty string")
    return value


def _decimal(record: dict[str, Any], key: str) -> Decimal:
    value = _field(record, key)
    # A JSON number would already have been through a float; only strings
    # carry an exact decimal.
    if not isinstance(value, str):
        raise BadReply(f"{key} is not a decimal string")
    try:
        d = Decimal(value.strip())
    except InvalidOperation:
        raise BadReply(f"{key} is not a decimal") from None
    if not d.is_finite():
        raise BadReply(f"{key} is not a finite decimal")
    return d


def decimal_text(d: Decimal) -> str:
    """Write d exactly, with no exponent and no trailing zeros."""
    if d == 0:
        return "0"
    return format(d.normalize(), "f")


def _opened_on(record: dict[str, Any]) -> str:
    value = _string(record, "created_at")
    try:
        t = datetime.fromisoformat(value)
    except ValueError:
        raise BadReply("created_at is not a timestamp") from None
    if t.tzinfo is None:
        raise BadReply("created_at has no time zone")
    return t.astimezone(ZoneInfo(EASTERN)).date().isoformat()


_SYMBOL = re.compile(r"^[A-Z][A-Z0-9.\-]{0,15}$")


def _symbol(value: Any) -> str:
    if not isinstance(value, str):
        raise BadReply("symbol is not a string")
    symbol = value.strip().upper()
    if not _SYMBOL.match(symbol):
        raise BadReply("symbol is not a ticker symbol")
    return symbol


@dataclass
class Broker:
    """What the broker operations need: the library, the data folder, a clock."""

    library: Library
    data_dir: Path
    now: Callable[[], datetime] = _utcnow

    def session(self) -> tuple[Session, str]:
        """Load the saved session and account, or raise a typed HelperError."""
        try:
            saved = brokerfile.read(self.data_dir)
        except brokerfile.BrokerFileMissing:
            raise HelperError(
                ErrorCode.LOGIN_NEEDED, f"nobody has logged in to the broker yet; {LOGIN_AGAIN}"
            ) from None
        except brokerfile.BrokerFileError as exc:
            raise HelperError(ErrorCode.BROKER_SETTINGS, str(exc)) from None
        if saved.expires_at <= self.now():
            raise HelperError(
                ErrorCode.LOGIN_NEEDED, f"the broker session has expired; {LOGIN_AGAIN}"
            )
        return Session(saved.token_type, saved.access_token), saved.account_number


@contextmanager
def _broker_call(op: str) -> Iterator[None]:
    """Turn the wrapper's errors into typed replies, with the helper's own words."""
    try:
        yield
    except BrokerAuthError:
        raise HelperError(
            ErrorCode.LOGIN_NEEDED, f"{op}: the broker refused the saved session; {LOGIN_AGAIN}"
        ) from None
    except BrokerCallError as exc:
        raise HelperError(ErrorCode.BROKER_ERROR, f"{op}: {exc.safe_message()}") from None
    except BadReply as exc:
        raise HelperError(
            ErrorCode.BAD_BROKER_REPLY, f"{op}: the broker's answer was not as expected: {exc}"
        ) from None


def holdings(broker: Broker, args: dict[str, Any]) -> dict[str, Any]:
    """Read the account's stock positions.

    Result::

        {"as_of": "2026-11-17T21:05:00Z",
         "holdings": [{"symbol": "ABC", "quantity": "10", "average_cost": "12.34",
                       "opened_on": "2025-03-04"}, ...]}

    Holdings are sorted by symbol. ``opened_on`` is the date, in New York, that
    the broker created the position. ``as_of`` is when the helper read them.
    """
    if args:
        raise HelperError(ErrorCode.BAD_REQUEST, "holdings takes no arguments")
    session, account_number = broker.session()
    lib = broker.library
    with _broker_call("holdings"):
        positions = lib.positions(session, account_number)
        as_of = broker.now()
        rows: dict[str, dict[str, str]] = {}
        for position in positions:
            if not isinstance(position, dict):
                raise BadReply("a position is not an object")
            if position.get("account_number", account_number) != account_number:
                raise BadReply("a position belongs to another account")
            quantity = _decimal(position, "quantity")
            if quantity < 0:
                raise BadReply("quantity is negative")
            if quantity == 0:
                continue
            average_cost = _decimal(position, "average_buy_price")
            if average_cost < 0:
                raise BadReply("average_buy_price is negative")
            opened_on = _opened_on(position)
            if isinstance(position.get("symbol"), str):
                symbol = _symbol(position["symbol"])
            else:
                symbol = _symbol(_field(lib.instrument(session, _string(position, "instrument")), "symbol"))
            if symbol in rows:
                raise BadReply("two positions share one symbol")
            rows[symbol] = {
                "symbol": symbol,
                "quantity": decimal_text(quantity),
                "average_cost": decimal_text(average_cost),
                "opened_on": opened_on,
            }
    return {"as_of": _timestamp(as_of), "holdings": [rows[s] for s in sorted(rows)]}


def cash(broker: Broker, args: dict[str, Any]) -> dict[str, Any]:
    """Read the account's cash.

    Result::

        {"as_of": "2026-11-17T21:05:00Z", "cash": "1234.56", "buying_power": "1234.56"}

    ``cash`` is the broker's cash figure and may be negative; ``buying_power``
    is what the broker says can be spent now.
    """
    if args:
        raise HelperError(ErrorCode.BAD_REQUEST, "cash takes no arguments")
    session, account_number = broker.session()
    with _broker_call("cash"):
        records = broker.library.accounts(session)
        as_of = broker.now()
        record = _the_account(records, account_number)
        amount = _decimal(record, "cash")
        buying_power = _decimal(record, "buying_power")
    return {
        "as_of": _timestamp(as_of),
        "cash": decimal_text(amount),
        "buying_power": decimal_text(buying_power),
    }


def account(broker: Broker, args: dict[str, Any]) -> dict[str, Any]:
    """Read the account's cash, buying power and total value.

    Result::

        {"as_of": "2026-11-17T21:05:00Z", "cash": "1234.56",
         "buying_power": "1200", "value": "5678.9"}

    ``cash`` and ``buying_power`` are the same figures ``cash`` reads.
    ``value`` is the portfolio record's ``equity``: the cash plus the holdings
    at the broker's latest prices, which the daily and intraday loss limits
    are measured against.
    """
    if args:
        raise HelperError(ErrorCode.BAD_REQUEST, "account takes no arguments")
    session, account_number = broker.session()
    lib = broker.library
    with _broker_call("account"):
        record = _the_account(lib.accounts(session), account_number)
        amount = _decimal(record, "cash")
        buying_power = _decimal(record, "buying_power")
        value = _decimal(lib.portfolio(session, account_number), "equity")
        as_of = broker.now()
    return {
        "as_of": _timestamp(as_of),
        "cash": decimal_text(amount),
        "buying_power": decimal_text(buying_power),
        "value": decimal_text(value),
    }


# The broker's dividend states, as sherwood names them. A state not listed
# is a bad reply, so a new one is never guessed at.
DIVIDEND_STATES = {
    "paid": "paid",
    "reinvested": "reinvested",
    "pending": "pending",
    "voided": "voided",
    "reverted": "voided",
}
_DIVIDEND_ID = re.compile(r"^[!-~]{1,128}$")
_DATE = re.compile(r"^\d{4}-\d{2}-\d{2}$")


def _paid_at(record: dict[str, Any]) -> str:
    value = _string(record, "paid_at")
    try:
        t = datetime.fromisoformat(value)
    except ValueError:
        raise BadReply("paid_at is not a timestamp") from None
    if t.tzinfo is None:
        raise BadReply("paid_at has no time zone")
    return _timestamp(t)


def _withheld(record: dict[str, Any], key: str) -> Decimal:
    if record.get(key) is None:
        return Decimal(0)
    d = _decimal(record, key)
    if d < 0:
        raise BadReply(f"{key} is negative")
    return d


def dividends(broker: Broker, args: dict[str, Any]) -> dict[str, Any]:
    """Read the account's dividends, paid and not yet paid.

    Result::

        {"as_of": "2026-11-17T21:05:00Z",
         "dividends": [{"id": "...", "symbol": "ABC", "amount": "4.1", "shares": "10",
                        "record_date": "2026-11-10", "paid_at": "2026-11-17T13:00:00Z",
                        "state": "paid"}, ...]}

    ``amount`` is the cash the dividend paid into the account: the broker's
    amount less any tax it withheld (``withholding``, ``nra_withholding``).
    ``state`` is paid, reinvested, pending or voided (the broker's voided and
    reverted); ``paid_at`` is set for a paid or reinvested one and empty
    otherwise. A record of another account is left out. Sorted by record
    date, then id.
    """
    if args:
        raise HelperError(ErrorCode.BAD_REQUEST, "dividends takes no arguments")
    session, account_number = broker.session()
    lib = broker.library
    mine = account_url(account_number)
    with _broker_call("dividends"):
        records = lib.dividends(session)
        as_of = broker.now()
        symbols: dict[str, str] = {}
        rows: dict[str, dict[str, str]] = {}
        for record in records:
            if not isinstance(record, dict):
                raise BadReply("a dividend is not an object")
            if record.get("account", mine) != mine:
                continue
            dividend_id = _string(record, "id")
            if not _DIVIDEND_ID.match(dividend_id):
                raise BadReply("id is not a short printable string")
            if dividend_id in rows:
                raise BadReply("two dividends share one id")
            state = DIVIDEND_STATES.get(_string(record, "state"))
            if state is None:
                raise BadReply("state is not one the helper knows")
            amount = _decimal(record, "amount")
            if amount < 0:
                raise BadReply("amount is negative")
            amount -= _withheld(record, "withholding") + _withheld(record, "nra_withholding")
            if amount < 0:
                raise BadReply("more was withheld than paid")
            shares = _decimal(record, "position")
            if shares < 0:
                raise BadReply("position is negative")
            record_date = _string(record, "record_date")
            if not _DATE.match(record_date):
                raise BadReply("record_date is not a date")
            paid_at = _paid_at(record) if state in ("paid", "reinvested") else ""
            url = _string(record, "instrument")
            if url not in symbols:
                symbols[url] = _symbol(_field(lib.instrument(session, url), "symbol"))
            rows[dividend_id] = {
                "id": dividend_id,
                "symbol": symbols[url],
                "amount": decimal_text(amount),
                "shares": decimal_text(shares),
                "record_date": record_date,
                "paid_at": paid_at,
                "state": state,
            }
    ordered = sorted(rows.values(), key=lambda r: (r["record_date"], r["id"]))
    return {"as_of": _timestamp(as_of), "dividends": ordered}


def _the_account(records: Any, account_number: str) -> dict[str, Any]:
    if not isinstance(records, list):
        raise BadReply("the account list is not a list")
    matches = [r for r in records if isinstance(r, dict) and r.get("account_number") == account_number]
    if len(matches) != 1:
        raise BadReply("the saved account is not exactly once in the broker's account list")
    return matches[0]


# --- Orders -------------------------------------------------------------------

# The order types sherwood sends, with the side each must have, and how each
# is put to the broker: (broker type, trigger, time in force, price field).
#
# - day_limit_buy: a limit buy, good for the day.
# - stop: a standing stop sell, good until cancelled, that becomes a market
#   sell when the price reaches the stop.
# - sell_at_open: a market sell, good for the day; sent before the open, it
#   is filled at the open.
# - limit_sell: a limit sell, good for the day: a scheduled strategy's trim
#   or exit, sent at one of its runs.
ORDER_TYPES: dict[str, tuple[str, str, str, str, str | None]] = {
    "day_limit_buy": ("buy", "limit", "immediate", "gfd", "price"),
    "stop": ("sell", "market", "stop", "gtc", "stop_price"),
    "sell_at_open": ("sell", "market", "immediate", "gfd", None),
    "limit_sell": ("sell", "limit", "immediate", "gfd", "price"),
}

# The order types that may be sent for extended hours: outside the regular
# session the broker takes limit orders only.
EXTENDED_TYPES = ("day_limit_buy", "limit_sell")

# How the pinned client library (robin-stocks 3.4.0, robinhood/orders.py,
# order()) names the sessions an order may work in: its market_hours field
# takes "regular_hours", "extended_hours" or "all_day_hours", with the
# extended_hours flag beside it. An order sent outside the regular session
# goes to the 24 Hour Market ("all_day_hours"), which covers the
# pre-market, after-hours and overnight sessions.
REGULAR_HOURS = "regular_hours"
ALL_DAY_HOURS = "all_day_hours"

# The broker's order states, and the status sherwood's adapter knows each by.
# A state not listed here is a malformed reply: the helper will not guess.
STATES = {
    "queued": "accepted",
    "unconfirmed": "accepted",
    "confirmed": "accepted",
    "pending": "accepted",
    "partially_filled": "partially_filled",
    "filled": "filled",
    "cancelled": "cancelled",
    "voided": "cancelled",
    "rejected": "rejected",
    "failed": "rejected",
    "expired": "expired",
}

# The statuses of an order still open at the broker.
OPEN_STATUSES = frozenset({"accepted", "partially_filled"})

_REF = re.compile(r"^[!-~]{1,128}$")
_ORDER_ID = re.compile(r"^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
_DETAIL = re.compile(r"^[ -~]{1,200}$")

# Places a share count may have; the Go side's quantities have at most six.
QUANTITY_PLACES = 6


def _bad(message: str) -> HelperError:
    return HelperError(ErrorCode.BAD_REQUEST, message)


def _only(op: str, args: dict[str, Any], required: tuple[str, ...], optional: tuple[str, ...] = ()) -> None:
    extra = sorted(set(args) - set(required) - set(optional))
    if extra:
        raise _bad(f"{op} does not take {', '.join(extra)}")
    missing = [k for k in required if k not in args]
    if missing:
        raise _bad(f"{op} needs {', '.join(missing)}")


def _ref_arg(op: str, args: dict[str, Any]) -> str:
    ref = args["ref"]
    if not isinstance(ref, str) or not _REF.match(ref):
        raise _bad(f"{op}: ref must be 1 to 128 printable characters with no spaces")
    return ref


def _places(d: Decimal) -> int:
    exponent = d.normalize().as_tuple().exponent
    return max(0, -exponent) if isinstance(exponent, int) else 0


def _amount_arg(op: str, args: dict[str, Any], key: str) -> Decimal:
    value = args[key]
    if not isinstance(value, str):
        raise _bad(f"{op}: {key} must be a decimal string")
    try:
        d = Decimal(value)
    except InvalidOperation:
        raise _bad(f"{op}: {key} is not a decimal") from None
    if not d.is_finite() or d <= 0:
        raise _bad(f"{op}: {key} must be more than zero")
    return d


def _price_arg(op: str, args: dict[str, Any], key: str) -> Decimal:
    price = _amount_arg(op, args, key)
    # The broker takes whole cents at a dollar and above, and up to four
    # places below. A price it would round is refused, never rounded here.
    allowed = 2 if price >= 1 else 4
    if _places(price) > allowed:
        raise _bad(f"{op}: {key} has more than {allowed} decimal places")
    return price


def _detail(record: dict[str, Any], status: str) -> str:
    if status == "rejected":
        reason = record.get("reject_reason")
        if isinstance(reason, str) and _DETAIL.match(reason):
            return reason
        return "the broker gave no reason it could pass on"
    if record.get("state") == "voided":
        return "the broker voided the order"
    return ""


def _report(record: Any, ref: str | None, states: dict[str, str] = STATES) -> dict[str, Any]:
    """The adapter's view of one broker order record.

    ``ref`` is sherwood's key when the caller knows it; an order found only in
    the broker's list carries just its client reference. ``states`` is the
    state table for the kind of order (stock or crypto).
    """
    if not isinstance(record, dict):
        raise BadReply("an order is not an object")
    broker_id = _string(record, "id")
    if not _ORDER_ID.match(broker_id):
        raise BadReply("id is not a UUID")
    reference = record.get("ref_id")
    if reference is not None and not isinstance(reference, str):
        raise BadReply("ref_id is not a string")
    state = _string(record, "state")
    if state not in states:
        raise BadReply("state is not one the helper knows")
    status = states[state]
    filled = _decimal(record, "cumulative_quantity")
    if filled < 0:
        raise BadReply("cumulative_quantity is negative")
    fill_price = None
    if filled > 0 and _field(record, "average_price") is not None:
        price = _decimal(record, "average_price")
        if price <= 0:
            raise BadReply("average_price is not more than zero")
        fill_price = decimal_text(price)
    return {
        "ref": ref,
        "client_ref": reference,
        "broker_id": broker_id,
        "status": status,
        "filled": decimal_text(filled),
        "fill_price": fill_price,
        "detail": _detail(record, status),
    }


def _check_account(record: Any, account_number: str) -> None:
    owner = record.get("account") if isinstance(record, dict) else None
    if owner is not None and (
        not isinstance(owner, str) or owner.rstrip("/") != account_url(account_number).rstrip("/")
    ):
        raise BadReply("an order belongs to another account")


def _refused_here(ref: str, reference: str, why: str) -> dict[str, Any]:
    """The answer for an order the broker said, before it was sent, it would not take."""
    return {
        "ref": ref,
        "client_ref": reference,
        "broker_id": None,
        "status": "rejected",
        "filled": "0",
        "fill_price": None,
        "detail": why,
    }


def place(broker: Broker, args: dict[str, Any]) -> dict[str, Any]:
    """Send one order to the broker, exactly once.

    Args::

        {"ref": "<idempotency key>", "symbol": "ABC", "side": "buy",
         "type": "day_limit_buy", "quantity": "10", "price": "12.34"}

    ``type`` is ``day_limit_buy`` (a buy; ``price`` is its limit), ``stop`` (a
    sell; ``price`` is its stop), ``sell_at_open`` (a sell; no ``price``) or
    ``limit_sell`` (a sell; ``price`` is its limit). Quantity and price are
    decimal strings. ``extended_hours``, optional and only ``true`` for a
    ``day_limit_buy`` or ``limit_sell``, sends the order to the 24 Hour
    Market, for an order sent outside the regular session.

    The broker's client reference is ``client_ref(ref)``, so a second send of
    the same key carries the same reference as the first.

    Result: an order report::

        {"ref": "<key>", "client_ref": "<uuid>", "broker_id": "<uuid>",
         "status": "accepted", "filled": "0", "fill_price": null, "detail": ""}

    When the broker lists no tradeable stock for the symbol, nothing is sent
    and the answer is ``rejected`` with ``broker_id`` null. Every failure is
    an error with its code; a failure after the order went out leaves its
    outcome unknown, and reconciliation's ``lookup`` settles it.
    """
    _only("place", args, ("ref", "symbol", "side", "type", "quantity"), ("price", "extended_hours"))
    ref = _ref_arg("place", args)
    symbol = args["symbol"]
    if not isinstance(symbol, str) or not _SYMBOL.match(symbol):
        raise _bad("place: symbol must be an upper-case ticker symbol")
    kind = args["type"]
    if kind not in ORDER_TYPES:
        raise _bad("place: type must be day_limit_buy, stop, sell_at_open or limit_sell")
    side, broker_type, trigger, time_in_force, price_field = ORDER_TYPES[kind]
    extended = args.get("extended_hours", False)
    if extended is not True and extended is not False:
        raise _bad("place: extended_hours must be true or false")
    if extended and kind not in EXTENDED_TYPES:
        raise _bad(f"place: a {kind} cannot be sent for extended hours, which take limit orders only")
    if args["side"] != side:
        raise _bad(f"place: a {kind} must be a {side}")
    quantity = _amount_arg("place", args, "quantity")
    if _places(quantity) > QUANTITY_PLACES:
        raise _bad(f"place: quantity has more than {QUANTITY_PLACES} decimal places")
    price = None
    if price_field is not None:
        if args.get("price") is None:
            raise _bad(f"place: a {kind} needs a price")
        price = _price_arg("place", args, "price")
    elif args.get("price") is not None:
        raise _bad(f"place: a {kind} takes no price")

    reference = client_ref(ref)
    session, account_number = broker.session()
    lib = broker.library
    with _broker_call("place"):
        listed = lib.instruments_for(session, symbol)
        matches = [i for i in listed if isinstance(i, dict) and i.get("symbol") == symbol]
        if not matches:
            return _refused_here(ref, reference, "the broker lists no stock with this symbol")
        if len(matches) > 1:
            raise BadReply("the broker lists the symbol more than once")
        instrument = matches[0]
        instrument_url = _string(instrument, "url")
        if not instrument_url.startswith(INSTRUMENTS_URL):
            raise BadReply("the instrument's url is not the broker's")
        if instrument.get("tradeable") is not True:
            return _refused_here(ref, reference, "the broker says this stock cannot be traded")
        payload: dict[str, Any] = {
            "account": account_url(account_number),
            "instrument": instrument_url,
            "symbol": symbol,
            "side": side,
            "quantity": decimal_text(quantity),
            "type": broker_type,
            "trigger": trigger,
            "time_in_force": time_in_force,
            "market_hours": ALL_DAY_HOURS if extended else REGULAR_HOURS,
            "extended_hours": extended,
            "ref_id": reference,
            "order_form_version": 4,
        }
        if price_field is not None:
            payload[price_field] = decimal_text(price)
        record = lib.place_order(session, payload)
        report = _report(record, ref)
        if report["client_ref"] != reference:
            raise BadReply("the broker answered about an order with another reference")
        _check_account(record, account_number)
    return report


def _find(broker: Broker, op: str, session: Session, account_number: str, ref: str) -> tuple[dict[str, Any], str]:
    reference = client_ref(ref)
    record = broker.library.order_by_ref(session, account_number, reference)
    if record is None:
        raise HelperError(ErrorCode.ORDER_NOT_FOUND, f"{op}: the broker lists no order with this reference")
    if not isinstance(record, dict) or record.get("ref_id") != reference:
        raise BadReply("the broker answered about an order with another reference")
    _check_account(record, account_number)
    return record, reference


def lookup(broker: Broker, args: dict[str, Any]) -> dict[str, Any]:
    """Read one order's status by sherwood's key.

    Args: ``{"ref": "<idempotency key>"}``. Result: an order report, as
    ``place`` gives. An order the broker does not list is the error
    ``order_not_found``.
    """
    _only("lookup", args, ("ref",))
    ref = _ref_arg("lookup", args)
    session, account_number = broker.session()
    with _broker_call("lookup"):
        record, _ = _find(broker, "lookup", session, account_number, ref)
        return _report(record, ref)


def cancel(broker: Broker, args: dict[str, Any]) -> dict[str, Any]:
    """Call off one open order by sherwood's key, asking the broker exactly once.

    Args: ``{"ref": "<idempotency key>"}``.

    The order is found by its client reference first. If it is already
    finished (filled, cancelled, rejected or expired), nothing is sent and the
    answer is its status, so calling off an order twice is harmless. Otherwise
    the broker is asked once to cancel it, and its acceptance of that request
    is answered as ``cancelled``, with the shares filled before it. A failure
    is an error with its code, and the order's real state is left for
    reconciliation's lookup.
    """
    _only("cancel", args, ("ref",))
    ref = _ref_arg("cancel", args)
    session, account_number = broker.session()
    with _broker_call("cancel"):
        record, _ = _find(broker, "cancel", session, account_number, ref)
        report = _report(record, ref)
        if report["status"] not in OPEN_STATUSES:
            return report
        broker.library.cancel_order(session, report["broker_id"])
    report["status"] = "cancelled"
    report["detail"] = ""
    return report


def open_orders(broker: Broker, args: dict[str, Any]) -> dict[str, Any]:
    """List the account's orders still open at the broker.

    Result::

        {"as_of": "2026-11-17T21:05:00Z", "orders": [<order report>, ...]}

    Each report's ``ref`` is null: the helper cannot turn a client reference
    back into sherwood's key, so the caller matches ``client_ref`` against
    ``client_ref(key)`` for the keys it holds. An order placed in the
    broker's own app carries a client reference no key gives, or none.
    Sorted by the broker's order id.
    """
    if args:
        raise HelperError(ErrorCode.BAD_REQUEST, "open_orders takes no arguments")
    session, account_number = broker.session()
    with _broker_call("open_orders"):
        records = broker.library.orders(session, account_number)
        as_of = broker.now()
        reports = []
        for record in records:
            report = _report(record, None)
            _check_account(record, account_number)
            if report["status"] in OPEN_STATUSES:
                reports.append(report)
    reports.sort(key=lambda r: r["broker_id"])
    return {"as_of": _timestamp(as_of), "orders": reports}


# --- Crypto orders --------------------------------------------------------------
#
# A coin is traded through the broker's crypto API ("nummus"), with the routes
# and the order payload of the pinned client library (robin-stocks 3.4.0,
# robinhood/orders.py order_crypto(), cancel_crypto_order(),
# get_all_crypto_orders(); robinhood/crypto.py load_crypto_profile() and
# get_crypto_info()). The helper sends only limit orders, which the library
# sends good until cancelled; sherwood cancels a working order itself.

# The order types a coin may be sent as, with the side each must have.
CRYPTO_ORDER_TYPES = {"day_limit_buy": "buy", "limit_sell": "sell"}

# How order_crypto() puts a limit order: type "limit", time in force "gtc".
CRYPTO_BROKER_TYPE = "limit"
CRYPTO_TIME_IN_FORCE = "gtc"

# The quote currency every coin is priced in, and the tradability a currency
# pair must have to take an order.
QUOTE_CURRENCY = "USD"
TRADABLE = "tradable"

# The crypto order states: the stock table's, plus "canceled", the spelling
# the crypto API uses (the library's order_crypto() docstring lists queued,
# confirmed, filled, failed and canceled).
CRYPTO_STATES = dict(STATES, canceled="cancelled")

# A coin's code, as the broker's currency pairs name it (asset_currency.code).
_COIN = re.compile(r"^[A-Z][A-Z0-9]{0,15}$")


def _crypto_account_id(records: Any) -> str:
    """The id of the one crypto account, as order_crypto() sends it."""
    if not isinstance(records, list) or len(records) != 1 or not isinstance(records[0], dict):
        raise BadReply("the broker does not list exactly one crypto account")
    return _string(records[0], "id")


def _code(currency: Any) -> Any:
    return currency.get("code") if isinstance(currency, dict) else None


def _the_pair(pairs: Any, coin: str) -> dict[str, Any] | None:
    """The coin's USD currency pair, or None when the broker lists none."""
    if not isinstance(pairs, list):
        raise BadReply("the currency pair list is not a list")
    matches = [
        p
        for p in pairs
        if isinstance(p, dict)
        and _code(p.get("asset_currency")) == coin
        and _code(p.get("quote_currency")) == QUOTE_CURRENCY
    ]
    if len(matches) > 1:
        raise BadReply("the broker lists the coin's USD pair more than once")
    if not matches:
        return None
    pair = matches[0]
    if not _ORDER_ID.match(_string(pair, "id")):
        raise BadReply("the currency pair's id is not a UUID")
    return pair


def _step(pair: dict[str, Any], key: str) -> Decimal:
    value = _decimal(pair, key)
    if value <= 0:
        raise BadReply(f"{key} is not more than zero")
    return value


def _on_step(value: Decimal, step: Decimal) -> bool:
    """Whether value is a whole multiple of step, exactly."""
    with localcontext() as ctx:
        ctx.prec = 80
        try:
            return value % step == 0
        except InvalidOperation:
            return False


def _crypto_report(record: Any, ref: str, reference: str, account_id: str | None) -> dict[str, Any]:
    report = _report(record, ref, CRYPTO_STATES)
    if report["client_ref"] != reference:
        raise BadReply("the broker answered about an order with another reference")
    owner = record.get("account_id")
    if account_id is not None and owner is not None and owner != account_id:
        raise BadReply("an order belongs to another account")
    return report


def crypto_place(broker: Broker, args: dict[str, Any]) -> dict[str, Any]:
    """Send one limit order for a coin to the broker, exactly once.

    Args::

        {"ref": "<idempotency key>", "symbol": "BTC", "side": "buy",
         "type": "day_limit_buy", "quantity": "0.0005", "price": "43210.5"}

    ``symbol`` is the coin's code (no ``CRYPTO:`` prefix). ``type`` is
    ``day_limit_buy`` (a buy) or ``limit_sell`` (a sell); ``price`` is the
    limit, in US dollars. Nothing else is taken: no stop, no market order, no
    ``extended_hours``.

    The order is looked for by its client reference first: if the broker
    already holds it, nothing is sent and the answer is its report, so a
    retried place never sends twice. Otherwise the coin's USD currency pair
    is read, and the order is answered ``rejected`` with a null ``broker_id``,
    without sending, when the broker lists no such pair, says it cannot be
    traded, or the quantity or price is off the pair's increments, below its
    smallest order or above its largest. Then the order goes out once, as the
    pinned library's order_crypto() builds it, with ``ref_id`` set to
    ``client_ref(ref)``.

    Result: an order report, as ``place`` gives.
    """
    op = "crypto_place"
    _only(op, args, ("ref", "symbol", "side", "type", "quantity", "price"))
    ref = _ref_arg(op, args)
    coin = args["symbol"]
    if not isinstance(coin, str) or not _COIN.match(coin):
        raise _bad(f"{op}: symbol must be an upper-case coin code, such as BTC")
    kind = args["type"]
    if kind not in CRYPTO_ORDER_TYPES:
        raise _bad(f"{op}: type must be day_limit_buy or limit_sell; a coin takes limit orders only")
    side = CRYPTO_ORDER_TYPES[kind]
    if args["side"] != side:
        raise _bad(f"{op}: a {kind} must be a {side}")
    quantity = _amount_arg(op, args, "quantity")
    price = _amount_arg(op, args, "price")

    reference = client_ref(ref)
    session, _ = broker.session()
    lib = broker.library
    with _broker_call(op):
        account_id = _crypto_account_id(lib.crypto_accounts(session))
        pair = _the_pair(lib.currency_pairs(session), coin)
        existing = lib.crypto_order_by_ref(session, reference)
        if existing is not None:
            report = _crypto_report(existing, ref, reference, account_id)
            if existing.get("side") != side or (
                pair is not None and existing.get("currency_pair_id") != pair["id"]
            ):
                raise HelperError(
                    ErrorCode.BAD_REQUEST,
                    f"{op}: the broker already holds a different order with this ref; nothing sent",
                )
            return report
        if pair is None:
            return _refused_here(ref, reference, "the broker lists no USD pair for this coin")
        if pair.get("tradability") != TRADABLE or pair.get("display_only") is True:
            return _refused_here(ref, reference, "the broker says this coin cannot be traded")
        if not _on_step(quantity, _step(pair, "min_order_quantity_increment")):
            return _refused_here(ref, reference, "the quantity is not on the coin's quantity increment")
        if not _on_step(price, _step(pair, "min_order_price_increment")):
            return _refused_here(ref, reference, "the price is not on the coin's price increment")
        if quantity < _step(pair, "min_order_size"):
            return _refused_here(ref, reference, "the quantity is below the coin's smallest order")
        if pair.get("max_order_size") is not None and quantity > _step(pair, "max_order_size"):
            return _refused_here(ref, reference, "the quantity is above the coin's largest order")
        payload: dict[str, Any] = {
            "account_id": account_id,
            "currency_pair_id": pair["id"],
            "price": decimal_text(price),
            "quantity": decimal_text(quantity),
            "ref_id": reference,
            "side": side,
            "time_in_force": CRYPTO_TIME_IN_FORCE,
            "type": CRYPTO_BROKER_TYPE,
        }
        record = lib.place_crypto_order(session, payload)
        return _crypto_report(record, ref, reference, account_id)


def _find_crypto(broker: Broker, op: str, session: Session, ref: str) -> tuple[dict[str, Any], str]:
    reference = client_ref(ref)
    record = broker.library.crypto_order_by_ref(session, reference)
    if record is None:
        raise HelperError(ErrorCode.ORDER_NOT_FOUND, f"{op}: the broker lists no order with this reference")
    if not isinstance(record, dict) or record.get("ref_id") != reference:
        raise BadReply("the broker answered about an order with another reference")
    return record, reference


def crypto_lookup(broker: Broker, args: dict[str, Any]) -> dict[str, Any]:
    """Read one crypto order's status by sherwood's key.

    Args: ``{"ref": "<idempotency key>"}``. Result: an order report. An order
    the broker does not list is the error ``order_not_found``.
    """
    _only("crypto_lookup", args, ("ref",))
    ref = _ref_arg("crypto_lookup", args)
    session, _ = broker.session()
    with _broker_call("crypto_lookup"):
        record, reference = _find_crypto(broker, "crypto_lookup", session, ref)
        return _crypto_report(record, ref, reference, None)


def crypto_cancel(broker: Broker, args: dict[str, Any]) -> dict[str, Any]:
    """Call off one open crypto order by sherwood's key, asking the broker once.

    Args: ``{"ref": "<idempotency key>"}``.

    The order is found by its client reference. The broker is asked to cancel
    it only while it is open and its record still carries a ``cancel_url``;
    that request's acceptance is answered as ``cancelled``, with the amount
    filled before it. Otherwise nothing is sent and the answer is the order's
    status as the broker gives it.
    """
    _only("crypto_cancel", args, ("ref",))
    ref = _ref_arg("crypto_cancel", args)
    session, _ = broker.session()
    with _broker_call("crypto_cancel"):
        record, reference = _find_crypto(broker, "crypto_cancel", session, ref)
        report = _crypto_report(record, ref, reference, None)
        link = _field(record, "cancel_url")
        if link is not None and not isinstance(link, str):
            raise BadReply("cancel_url is not a string")
        if report["status"] not in OPEN_STATUSES or link is None:
            return report
        broker.library.cancel_crypto_order(session, report["broker_id"])
    report["status"] = "cancelled"
    report["detail"] = ""
    return report


# The operations that need no broker. The serving process adds the broker
# operations with broker_ops.
OPS: dict[str, Handler] = {"ping": ping}


def broker_ops(broker: Broker) -> dict[str, Handler]:
    """Every operation the helper offers, with the broker ones bound to broker."""
    return {
        "ping": ping,
        "holdings": lambda args: holdings(broker, args),
        "cash": lambda args: cash(broker, args),
        "account": lambda args: account(broker, args),
        "dividends": lambda args: dividends(broker, args),
        "place": lambda args: place(broker, args),
        "cancel": lambda args: cancel(broker, args),
        "lookup": lambda args: lookup(broker, args),
        "open_orders": lambda args: open_orders(broker, args),
        "crypto_place": lambda args: crypto_place(broker, args),
        "crypto_cancel": lambda args: crypto_cancel(broker, args),
        "crypto_lookup": lambda args: crypto_lookup(broker, args),
    }


def default_broker(data_dir: str | os.PathLike[str] = DEFAULT_DATA_DIR) -> Broker:
    """The broker the real helper uses: the real library, loaded on first use."""
    return Broker(library=RobinStocks(), data_dir=Path(data_dir))
