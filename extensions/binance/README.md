# Binance

[简体中文](README.zh-CN.md)

Read your Binance account in Persona and, after a confirmation on your phone, place or cancel single spot, USDⓈ-M and COIN-M futures orders within guards you set, or run an isolated paper-trading mode that sends no orders to the exchange.

## What it does

Read tools (also available to coding agents): `binance_overview`, `binance_balances`, `binance_positions`, `binance_open_orders`, `binance_order`, `binance_trades`, `binance_income`, `binance_transfers` (deposit and withdrawal records only), `binance_price`, `binance_limits`, `binance_status`.

Live writes (assistant only, default to phone confirmation through `confirm_always`): `binance_spot_order`, `binance_spot_cancel`, `binance_usdm_order`, `binance_usdm_cancel`, `binance_coinm_order`, `binance_coinm_cancel`. Orders are `LIMIT` or `MARKET`; futures orders support `reduce_only` (one-way mode) and `position_side` (hedge mode). Two additional account writes are **off by default** and only advertised and allowed when explicitly enabled in settings: `binance_usdm_set_leverage` (`allow_leverage_change`, whitelisted USDⓈ-M symbols up to `max_leverage`) and `binance_usdt_transfer` (`allow_usdt_transfer`, same-account USDT between spot and USDⓈ-M wallets up to `max_order_usdt`).

Not offered, and not reachable: withdrawals, external or non-USDT transfers, loans, margin-mode changes, conditional orders (stop, OCO, algo), batch orders or cancel-all. The client only calls the endpoints in [endpoints.go](endpoints.go) and validates the asset and wallet directions of every transfer before signing; `endpoints_test.go` enforces the allowlist and parameter checks.

Inbox items (with a fallback tier, and pushed when urgent): `liq_risk`, `position_change` (a position changed without an order from Persona), `order_filled`, `order_rejected`, `price_move`, `deposit`, `withdrawal`, `key_problem`.

## Guards

Every write defaults to phone confirmation (`confirm_always`). With `auto_confirm_max_usdt` > 0 and an explicit Hub `guarded-auto-confirm-v1` policy, eligible spot and USDⓈ-M orders and cancels can run without a phone card in an owner conversation; every order is still checked at card/describe time and rechecked with a fresh price (and live USDⓈ-M leverage) before submission, and auto-confirmed USDⓈ-M cancels re-verify the original order notional and current guards:

| Setting | Default |
| --- | --- |
| `proxy_url` | empty (direct through the hub's egress) |
| `allow_extra_key_perms` | off (`false`; rejects keys with withdrawal, transfer, loan, options, portfolio-margin, FIX-trade or unknown permissions; reading, trading and IP whitelist are always required) |
| `trading_enabled` | off (`false`) |
| `allow_leverage_change` | off (`false`; enables `binance_usdm_set_leverage` for whitelisted symbols up to `max_leverage`) |
| `allow_usdt_transfer` | off (`false`; enables `binance_usdt_transfer` between own spot and USDⓈ-M wallets and permits `permitsUniversalTransfer` on the key) |
| `paper_trading` | off (`false`) |
| `markets` | `spot` |
| `symbol_whitelist` | empty (nothing may be traded); entries are exact symbols or one-`*` globs, optionally prefixed `spot:`/`usdm:`/`coinm:` (e.g. `usdm:*USDT` covers every USDⓈ-M USDT perpetual; at most 200 entries) |
| `auto_confirm_max_usdt` | `0` (disabled; every write requires phone confirmation) |
| `max_order_usdt` | 200 (also caps single USDT transfers when `allow_usdt_transfer` is enabled) |
| `max_daily_usdt` | 1000 (reset at 00:00 in `timezone`; reduce-only orders and cancels do not count) |
| `max_orders_per_day` | 20 |
| `max_leverage` | 5 (caps leverage for opening futures positions and `binance_usdm_set_leverage`) |
| `limit_deviation_pct` | 5 |
| `market_orders` | on (`true`) |
| `market_slippage_pct` | 1 (a market order is refused when the price moved more than this since the card) |

Whitelist entries are exact symbols (`BTCUSDT`) or globs with one `*` (`*USDT`, `BTC*`), optionally scoped with a `spot:`, `usdm:` or `coinm:` prefix (`usdm:*USDT` = every USDⓈ-M USDT perpetual, including USDT-margined traditional-asset perpetuals). A bare `*` requires a market prefix. Globs only widen which symbols pass the whitelist gate; every other guard (trading toggle, market toggle, key permissions, per-order and daily caps, order count, leverage cap, price deviation, slippage, position checks, TRADING status and fresh rules/prices) still applies to every matched order, and newly listed symbols are covered without editing settings.

Each card yields at most one order: the order's `newClientOrderId` is derived from the hub's request id, and a repeated request returns the first result. A rejected order gives its allowance back. A failed send whose outcome is open (lost connection, timeout, any 5xx) is never sent again: the order is looked up by its client id; only Binance answering "no such order" twice gives the allowance back, otherwise the order is marked unknown, its allowance stays used and you get a push to check it. Open orders carry their amount into the next day's allowance, and a market order counts its worst case (price now plus the slippage guard).

## Paper trading

With `paper_trading` and `trading_enabled` on, the write catalog switches exclusively to `binance_paper_spot_order`, `binance_paper_usdm_order` and `binance_paper_coinm_order` (live order and cancel actions are rejected while paper mode is active, and paper actions are rejected in live mode).

- **Zero exchange writes**: paper orders fetch a fresh price, run all order guards (whitelist, per-order/daily limits, price deviation, market slippage, leverage/position checks) and record results and daily allowance in an independent `paper-ledger.json`, never calling Binance's order or cancel endpoints.
- **Keyless spot simulation**: spot paper trading works using public market data without configuring an API key. Futures paper trading still needs an API key to read position mode, leverage and open positions.
- **Execution model**: market orders simulate a fill at the fresh reference price. Limit orders simulate a fill at the limit price if the reference price reaches it immediately, and otherwise record an unfilled (`EXPIRED`) attempt that still consumes daily allowance. There are no resting paper orders to cancel, and the simulator does not model fees, order-book depth, partial fills or a virtual account balance.

## Set up

1. Create an Ed25519 key pair on the hub machine: `openssl genpkey -algorithm ed25519 -out binance.pem` and `openssl pkey -in binance.pem -pubout -out binance.pub.pem`.
2. In Binance API Management create a self-generated API key with the public key. Enable **Reading** and the trading you want (**Spot & Margin Trading** and/or **Futures**). Leave withdrawals, internal transfer, universal transfer, margin loans, options and portfolio margin off (enable **Permits Universal Transfer** only if you also turn on `allow_usdt_transfer`). Restrict access to trusted IPs: the public IP Binance sees from the hub (or from your proxy below).
3. In **Settings › Extensions › 币安**, enter the API key and the private key (PEM). Saving checks the key with Binance first and refuses one with disallowed permissions (unless explicitly opted in via `allow_usdt_transfer` or `allow_extra_key_perms`), missing IP whitelist, or missing read/trade permissions.
4. Optionally set `proxy_url` (empty by default) to an HTTP CONNECT proxy running on the hub machine as `http://host.persona.internal:<port>`. In the sandbox the extension reaches it through the hub's egress proxy, then tunnels to Binance through it.
5. Turn on `trading_enabled` and add the symbols you allow to `symbol_whitelist` (or enable `paper_trading` first to verify workflows without placing real orders).

Keys and the private key go only through the hub's encrypted secret flow; they are never logged or sent anywhere but Binance (the key as the `X-MBX-APIKEY` header, signatures in the query).

## Verify

```sh
go -C extensions/binance test -race ./...
scripts/package.sh binance
```

The tests use a synthetic Binance server and an ephemeral key generated per run; they need no real account.
