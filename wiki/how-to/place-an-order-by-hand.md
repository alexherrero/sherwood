# Place an order by hand

> [!NOTE]
> **Goal:** place a buy or sell for one strategy yourself, or propose orders now from the latest signals.
> **Prereqs:** sherwood running on the NAS, as in [Install sherwood on the NAS](install-sherwood-on-the-nas), and your phone listed under `approval_devices`.

This page shows you how to direct a strategy yourself from the phone app. You can place a single buy or sell for one strategy, or have sherwood turn the latest signals into orders right away instead of waiting for the evening run. Both work only on an approval device, in paper and live mode alike. Nothing here is financial advice.

Neither action gets around the risk check. Every order passes it when you place it and again just before 09:35, and the strategy's daily order limit counts it like any other.

## When the order goes out

Sherwood sends orders once a trading day, at 09:35 ET.

- Placed **before 09:35 on a trading day**, an order goes out at 09:35 that same day.
- Placed **any other time**, it goes out at 09:35 on the next trading day.

The card on the strategy's page names the day before you place anything. In paper mode the order fills after that day's close. In live mode it goes to your broker. Real orders need live mode turned on, as in [Run the first live session](run-the-first-live-session).

## Buy or sell for one strategy

1. Open the strategy's page: tap its row on **Home**, or its name under **Place an order by hand** on **Orders**. To buy more of a stock you hold or sell it, open the stock from **Holdings** instead and tap **Buy more** or **Sell** beside the strategy: the form opens with the stock filled in.
2. Tap **Buy or sell** at the top of the strategy's page to jump to **Place an order by hand**. The card shows only on an approval device.
3. To buy, type the stock symbol and either the dollars to spend or the shares. Then tap **Place buy**.
   - The buy is a day limit order. The limit is a small margin (`buy_limit_margin`, in the [settings and strategy file reference](../reference/settings-and-strategy-files)) above the latest checked close.
   - Dollars buy as many whole shares as they cover at that limit. Fractional shares work only when `fractional_shares` is on.
   - The money comes out of that strategy's book.
4. To sell, pick one of the strategy's holdings, then type the shares or tick **Sell them all**. Then tap **Place sell**. It sells at the open.
5. The page says what happened:
   - **Placed and approved:** the order waits for 09:35. It shows under **Recent orders**, and in **Activity** with its history.
   - **Not placed: the risk check refused it:** the order is recorded as blocked, with the reason. A common reason is the daily order limit: a strategy that already has three orders for the day takes no fourth. If only a limit you set stopped it, open **Orders** and tap **Send anyway** on it before 09:35. The page lists what it goes over, and a second tap sends it.
   - **Not placed:** nothing was recorded. The notice says why. For example, the stock has no checked close yet, or the strategy holds fewer shares than you asked to sell.

A stock needs a checked close before you can buy it by hand. If it has none, add it to the watchlist in the strategy file or from the Feed. The next evening run then checks its price.

A strategy with its own `runs:` times, such as a coin strategy, takes no order by hand. Its orders go out at those runs, priced at the run.

## Propose now

Use this when the evening run made no orders for a strategy that should have some. One case: you added a strategy after that evening's run had finished.

1. Open **Orders**.
2. The **Propose now** card names the trading day its orders would be for; **Learn more** names the day its signals are from. Tap **Propose now**.
3. The notice says how many orders it made, how many the risk check blocked, and why any signal made no order.
4. With automatic orders on, the new orders go out at 09:35 on their trading day unless you decline them on the same page first. With them off, approve them there before then.

Propose now never runs the rules again: it uses the signals the last evening run recorded. Pressing it twice makes no second set of orders. If that trading day's market has already opened, it proposes nothing.
