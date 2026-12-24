import argparse
import datetime
import json
import os
from decimal import Decimal
from pathlib import Path
from typing import Any

import pymysql
import psycopg
from dotenv import load_dotenv

# Ladda .env från projektroten
load_dotenv(Path(__file__).resolve().parent.parent / ".env")


# =============================================================================
# Hjälpfunktioner (samma defensiva normalisering som i gamla TS-skriptet)
# =============================================================================

def get_ci(row: dict[str, Any], *names: str) -> Any:
    """Skiftlägesokänslig uppslagning av kolumnnamn."""
    for name in names:
        if name in row:
            return row[name]
    lower_map = {k.lower(): k for k in row.keys()}
    for name in names:
        key = lower_map.get(name.lower())
        if key is not None:
            return row[key]
    return None


def to_str(val: Any) -> str | None:
    if val is None:
        return None
    s = str(val).strip()
    return s if s != "" else None


def to_int(val: Any) -> int | None:
    if val is None or val == "":
        return None
    try:
        return int(float(val))
    except (ValueError, TypeError):
        return None


def to_float(val: Any) -> float | None:
    if val is None or val == "":
        return None
    try:
        f = float(val)
        return f if f == f else None  # filtrera NaN
    except (ValueError, TypeError):
        return None


def to_bool(val: Any, default: bool = False) -> bool:
    if val is None or val == "":
        return default
    if isinstance(val, bool):
        return val
    if isinstance(val, (bytes, bytearray)):
        return val != b"\x00" and len(val) > 0
    if isinstance(val, (int, float)):
        return val != 0
    s = str(val).strip().lower()
    if s in ("1", "true", "yes", "ja", "y"):
        return True
    if s in ("0", "false", "no", "nej", "n"):
        return False
    return default


def json_safe(val: Any) -> Any:
    """Gör MySQL-värden säkra för PostgreSQL JSONB."""
    if val is None:
        return None
    if isinstance(val, Decimal):
        return float(val)
    if isinstance(val, (datetime.datetime, datetime.date)):
        return val.isoformat()
    if isinstance(val, datetime.timedelta):
        return str(val)
    if isinstance(val, (bytes, bytearray)):
        return val.decode("utf-8", errors="replace")
    return val


def extract_extra(row: dict[str, Any], known_lower: set[str]) -> str:
    extra = {
        k: json_safe(v)
        for k, v in row.items()
        if k.lower() not in known_lower and v is not None and v != ""
    }
    return json.dumps(extra, ensure_ascii=False, default=str)



def fetch_table(my_cur, table_lookup: dict[str, str], logical_name: str) -> list[dict[str, Any]]:
    actual = table_lookup.get(logical_name.lower())
    if not actual:
        print(f"  [SKIP] Tabellen '{logical_name}' hittades inte i MySQL.")
        return []
    my_cur.execute(f"SELECT * FROM `{actual}`")
    rows = my_cur.fetchall()
    print(f"  [READ] {actual}: {len(rows)} rader")
    return rows


# =============================================================================
# Tabellmigreringar
# =============================================================================

def migrate_articles(my_cur, pg_cur, tables: dict[str, str], dry_run: bool) -> dict[str, int]:
    rows = fetch_table(my_cur, tables, "Artiklar")
    art_map: dict[str, int] = {}

    for idx, r in enumerate(rows):
        banco_art = to_str(get_ci(r, "Banco_Art")) or f"row_{idx}"
        line_settings = {
            "co2_setting_l1": to_float(get_ci(r, "co2_Setting_L1")),
            "mixer_setting_l1": to_float(get_ci(r, "Mixer_Setting_L1")),
            "co2_setting_l2": to_float(get_ci(r, "co2_Setting_L2")),
            "mixer_setting_l2": to_float(get_ci(r, "Mixer_Setting_L2")),
            "mixer_water_setting_l2": to_float(get_ci(r, "Mixer_Water_Setting_L2")),
        }
        line_settings = {k: v for k, v in line_settings.items() if v is not None}

        if dry_run:
            art_map[banco_art] = idx + 1
            continue

        pg_cur.execute("""
            INSERT INTO articles (
                banco_art, customer_art, name, name_print, brand, product_type,
                status, active, gtin, gtin_dfp, gtin_pallet, bb_days, product_size_ml,
                can_type, lid_type, dfp_tray, dfp_size, dfps_per_pallet, pallet_type,
                co2_nominal, brix_nominal, pasteur_temp, line_settings,
                recipe_file, logotype_image, has_can_label, can_label_name, can_label_image,
                notes, editor
            ) VALUES (
                %s, %s, %s, %s, %s, %s,
                %s, %s, %s, %s, %s, %s, %s,
                %s, %s, %s, %s, %s, %s,
                %s, %s, %s, %s::jsonb,
                %s, %s, %s, %s, %s,
                %s, %s
            )
            ON CONFLICT (banco_art) DO UPDATE SET
                customer_art = EXCLUDED.customer_art,
                name = EXCLUDED.name,
                name_print = EXCLUDED.name_print,
                status = EXCLUDED.status,
                active = EXCLUDED.active,
                co2_nominal = EXCLUDED.co2_nominal,
                brix_nominal = EXCLUDED.brix_nominal,
                line_settings = EXCLUDED.line_settings,
                updated_at = NOW()
            RETURNING id
        """, (
            banco_art,
            to_str(get_ci(r, "Customer_Art")),
            to_str(get_ci(r, "Name")) or banco_art,
            to_str(get_ci(r, "Name_Print")),
            to_str(get_ci(r, "Brand")),
            to_str(get_ci(r, "Product_Type")),
            to_str(get_ci(r, "status")) or "Godkänd",
            to_bool(get_ci(r, "active"), True),
            to_str(get_ci(r, "GTIN")),
            to_str(get_ci(r, "GTIN_DFP")),
            to_str(get_ci(r, "GTIN_Pallet")),
            to_int(get_ci(r, "BB")),
            to_float(get_ci(r, "Product_Size")),
            to_str(get_ci(r, "Can")),
            to_str(get_ci(r, "Lid")),
            to_str(get_ci(r, "DFP_Tray")),
            to_int(get_ci(r, "DFP_Size")),
            to_int(get_ci(r, "DFPs_Per_Pallet")),
            to_str(get_ci(r, "Pallet_Type")),
            to_float(get_ci(r, "co2_Nominal")),
            to_float(get_ci(r, "Brix_Nominal")),
            to_str(get_ci(r, "Pasteur_Temp")),
            json.dumps(line_settings),
            to_str(get_ci(r, "Recepie_file", "Recipe_file")),
            to_str(get_ci(r, "Logotype_Image")),
            to_bool(get_ci(r, "Has_Can_Label"), False),
            to_str(get_ci(r, "Can_Label_Name")),
            to_str(get_ci(r, "Can_Label_Image")),
            to_str(get_ci(r, "Notes")),
            to_str(get_ci(r, "Editor")),
        ))
        art_map[banco_art] = pg_cur.fetchone()[0]

    return art_map


def migrate_staff(my_cur, pg_cur, tables: dict[str, str], dry_run: bool) -> None:
    rows = fetch_table(my_cur, tables, "Personal")
    if dry_run:
        return

    for idx, r in enumerate(rows):
        legacy_id = to_str(get_ci(r, "ID", "id")) or f"staff_{idx}"
        personal_id = to_str(get_ci(r, "PersonalID")) or legacy_id
        email = to_str(get_ci(r, "Email"))
        pg_cur.execute("""
            INSERT INTO staff (legacy_id, personal_id, name, email, phone, shift_team, is_admin)
            VALUES (%s, %s, %s, %s, %s, %s, %s)
            ON CONFLICT (legacy_id) DO UPDATE SET
                name = EXCLUDED.name,
                email = EXCLUDED.email,
                phone = EXCLUDED.phone,
                shift_team = EXCLUDED.shift_team,
                is_admin = EXCLUDED.is_admin
        """, (
            legacy_id,
            personal_id,
            to_str(get_ci(r, "Name")) or "",
            email.lower() if email else None,
            to_str(get_ci(r, "Phone")),
            to_str(get_ci(r, "ShiftTeam")),
            to_bool(get_ci(r, "Admin"), False),
        ))


def migrate_machines(my_cur, pg_cur, tables: dict[str, str], dry_run: bool) -> dict[str, int]:
    rows = fetch_table(my_cur, tables, "Maskiner")
    machine_map: dict[str, int] = {}
    known = {"maskinid", "id", "machineid", "line", "name"}

    for idx, r in enumerate(rows):
        maskin_id = to_str(get_ci(r, "MaskinID", "id", "MachineID")) or f"machine_{idx}"
        if dry_run:
            machine_map[maskin_id] = idx + 1
            continue

        pg_cur.execute("""
            INSERT INTO machines (maskin_id, line, name, extra)
            VALUES (%s, %s, %s, %s::jsonb)
            ON CONFLICT (maskin_id) DO UPDATE SET
                line = EXCLUDED.line,
                name = EXCLUDED.name,
                extra = EXCLUDED.extra
            RETURNING id
        """, (
            maskin_id,
            to_str(get_ci(r, "Line")) or "",
            to_str(get_ci(r, "Name")) or maskin_id,
            extract_extra(r, known),
        ))
        machine_map[maskin_id] = pg_cur.fetchone()[0]

    return machine_map


def migrate_orders(my_cur, pg_cur, tables: dict[str, str], art_map: dict[str, int], dry_run: bool) -> None:
    rows = fetch_table(my_cur, tables, "Produktion")
    if dry_run:
        return

    known = {
        "id", "appsheet_id", "order_id", "orderid", "banco_art", "bancoart",
        "name", "amount", "result", "line", "status", "week", "year",
        "sort_order", "sortorder", "comment", "planned_date", "planneddate", "shift",
    }

    for idx, r in enumerate(rows):
        legacy_id = to_str(get_ci(r, "id", "appsheet_id", "Order_ID", "OrderID")) or f"order_{idx}"
        banco_art = to_str(get_ci(r, "Banco_Art", "bancoArt")) or ""
        article_id = art_map.get(banco_art)

        pg_cur.execute("""
            INSERT INTO production_orders (
                legacy_id, article_id, banco_art, name, amount, result,
                line, status, week, year, sort_order, planned_date, shift, comment, extra
            ) VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s::jsonb)
            ON CONFLICT (legacy_id) DO UPDATE SET
                amount = EXCLUDED.amount,
                result = EXCLUDED.result,
                line = EXCLUDED.line,
                status = EXCLUDED.status,
                comment = EXCLUDED.comment,
                updated_at = NOW()
        """, (
            legacy_id,
            article_id,
            banco_art,
            to_str(get_ci(r, "Name", "name")) or "",
            to_int(get_ci(r, "Amount", "amount")) or 0,
            to_int(get_ci(r, "Result", "result")) or 0,
            to_str(get_ci(r, "Line", "line")) or "BACKLOG",
            to_str(get_ci(r, "Status", "status")) or "Planerad",
            to_int(get_ci(r, "Week", "week")),
            to_int(get_ci(r, "Year", "year")),
            to_int(get_ci(r, "sort_order", "sortOrder")) or idx + 1,
            get_ci(r, "Planned_Date", "plannedDate"),
            to_str(get_ci(r, "Shift", "shift")),
            to_str(get_ci(r, "comment", "Comment")) or "",
            extract_extra(r, known),
        ))


def migrate_change_log(my_cur, pg_cur, tables: dict[str, str], dry_run: bool) -> None:
    rows = fetch_table(my_cur, tables, "change_log")
    if dry_run:
        return

    for r in rows:
        log_id = to_int(get_ci(r, "log_id", "id", "ID"))
        if log_id is None:
            continue
        pg_cur.execute("""
            INSERT INTO change_log (
                legacy_log_id, table_name, record_id, action,
                old_value, new_value, changed_by, changed_at
            ) VALUES (%s, %s, %s, %s, %s, %s, %s, COALESCE(%s, NOW()))
            ON CONFLICT (legacy_log_id) DO NOTHING
        """, (
            log_id,
            to_str(get_ci(r, "table_name")) or "Artiklar",
            to_str(get_ci(r, "record_id")) or "",
            to_str(get_ci(r, "action")) or "",
            to_str(get_ci(r, "old_value")) or "",
            to_str(get_ci(r, "new_value")) or "",
            to_str(get_ci(r, "changed_by")) or "",
            get_ci(r, "changed_at"),
        ))


def migrate_history(
    my_cur,
    pg_cur,
    tables: dict[str, str],
    art_map: dict[str, int],
    machine_map: dict[str, int],
    dry_run: bool,
) -> None:
    # 1. Skift
    shifts = fetch_table(my_cur, tables, "Skift")
    if not dry_run:
        for idx, r in enumerate(shifts):
            legacy_id = to_str(get_ci(r, "ID", "id", "appsheet_id")) or f"shift_{idx}"
            pg_cur.execute("""
                INSERT INTO shifts (legacy_id, line, shift_team, data)
                VALUES (%s, %s, %s, %s::jsonb)
                ON CONFLICT (legacy_id) DO UPDATE SET data = EXCLUDED.data
            """, (
                legacy_id,
                to_str(get_ci(r, "Line", "Linje")),
                to_str(get_ci(r, "ShiftTeam", "Skiftlag")),
                extract_extra(r, set()),
            ))

    # 2. Checklistor
    checklists = fetch_table(my_cur, tables, "Checklistor")
    if not dry_run:
        for idx, r in enumerate(checklists):
            legacy_id = to_str(get_ci(r, "ID", "id", "appsheet_id")) or f"chk_{idx}"
            pg_cur.execute("""
                INSERT INTO checklists (legacy_id, data)
                VALUES (%s, %s::jsonb)
                ON CONFLICT (legacy_id) DO UPDATE SET data = EXCLUDED.data
            """, (legacy_id, extract_extra(r, set())))

    # 3. Batcher
    batches = fetch_table(my_cur, tables, "Batcher")
    batch_map: dict[str, int] = {}
    for idx, r in enumerate(batches):
        legacy_id = to_str(get_ci(r, "appsheet_id", "BatchID", "id", "ID")) or f"batch_{idx}"
        batch_nr = to_str(get_ci(r, "Batch", "BatchNr", "BatchID")) or legacy_id
        banco_art = to_str(get_ci(r, "Banco_Art", "Artikel")) or ""
        if dry_run:
            batch_map[legacy_id] = idx + 1
            continue

        pg_cur.execute("""
            INSERT INTO batches (
                legacy_id, batch_number, article_id, line, status,
                startup_checks, extra
            ) VALUES (%s, %s, %s, %s, 'archived', %s::jsonb, %s::jsonb)
            ON CONFLICT (legacy_id) DO UPDATE SET
                extra = EXCLUDED.extra,
                updated_at = NOW()
            RETURNING id
        """, (
            legacy_id,
            batch_nr,
            art_map.get(banco_art),
            to_str(get_ci(r, "Line", "Linje")),
            json.dumps({"productSheet": "OK"}),
            extract_extra(r, set()),
        ))
        batch_map[legacy_id] = pg_cur.fetchone()[0]

    # 4. Kontroller (kopplas till batch_id via batch_map)
    controls = fetch_table(my_cur, tables, "Kontroller")
    orphan_controls = 0
    if not dry_run:
        for idx, r in enumerate(controls):
            legacy_id = to_str(get_ci(r, "appsheet_id", "id", "ID", "ControlID")) or f"ctrl_{idx}"
            parent_raw = to_str(get_ci(r, "parent_batch_id", "BatchID", "Batch_Ref"))
            batch_id = batch_map.get(parent_raw) if parent_raw else None
            if batch_id is None:
                orphan_controls += 1
                continue

            pg_cur.execute("""
                INSERT INTO batch_controls (
                    legacy_id, batch_id, operator_name, brix, co2, temperature, comment, extra
                ) VALUES (%s, %s, %s, %s, %s, %s, %s, %s::jsonb)
                ON CONFLICT (legacy_id) DO UPDATE SET
                    extra = EXCLUDED.extra,
                    updated_at = NOW()
            """, (
                legacy_id,
                batch_id,
                to_str(get_ci(r, "Operator", "Signatur", "Name")),
                to_float(get_ci(r, "Brix")),
                to_float(get_ci(r, "CO2", "co2")),
                to_float(get_ci(r, "Temp", "Temperature")),
                to_str(get_ci(r, "Comment", "Kommentar")),
                extract_extra(r, set()),
            ))
    if orphan_controls:
        print(f"  [WARN] {orphan_controls} kontroller saknade matchande batch i 'Batcher' och hoppades över.")

    # 5. Stopp
    stops = fetch_table(my_cur, tables, "Stopp")
    if not dry_run:
        for idx, r in enumerate(stops):
            legacy_id = to_str(get_ci(r, "appsheet_id", "StopID", "id", "ID")) or f"stop_{idx}"
            parent_raw = to_str(get_ci(r, "parent_batch_id", "BatchID", "Batch_Ref"))
            maskin_raw = to_str(get_ci(r, "MaskinID", "MachineID", "Maskin"))
            pg_cur.execute("""
                INSERT INTO stops (
                    legacy_id, batch_id, machine_id, duration_min, reason, comment, extra
                ) VALUES (%s, %s, %s, %s, %s, %s, %s::jsonb)
                ON CONFLICT (legacy_id) DO UPDATE SET extra = EXCLUDED.extra
            """, (
                legacy_id,
                batch_map.get(parent_raw) if parent_raw else None,
                machine_map.get(maskin_raw) if maskin_raw else None,
                to_int(get_ci(r, "Duration", "Minuter", "Tid")),
                to_str(get_ci(r, "Reason", "Orsak")),
                to_str(get_ci(r, "Comment", "Kommentar")),
                extract_extra(r, set()),
            ))

    # 6. Avvikelser
    deviations = fetch_table(my_cur, tables, "Avvikelser")
    if not dry_run:
        for idx, r in enumerate(deviations):
            legacy_id = to_str(get_ci(r, "appsheet_id", "AvvikelseID", "DeviationID", "id", "ID")) or f"dev_{idx}"
            pg_cur.execute("""
                INSERT INTO deviations (legacy_id, description, extra)
                VALUES (%s, %s, %s::jsonb)
                ON CONFLICT (legacy_id) DO UPDATE SET extra = EXCLUDED.extra
            """, (
                legacy_id,
                to_str(get_ci(r, "Description", "Beskrivning", "Avvikelse")),
                extract_extra(r, set()),
            ))


# =============================================================================
# Main
# =============================================================================

def main() -> None:
    parser = argparse.ArgumentParser(description="Migrera BancoMySQL -> PostgreSQL")
    parser.add_argument("--execute", action="store_true", help="Skriv skarpt till PostgreSQL (annars dry-run)")
    parser.add_argument("--no-history", action="store_true", help="Hoppa över historiktabeller")
    args = parser.parse_args()

    dry_run = not args.execute
    print(f"=== Substrum Migrering (läge: {'DRY-RUN' if dry_run else 'SKARP SKRIVNING'}) ===")

    my_conn = pymysql.connect(
        host=os.environ["MYSQL_HOST"],
        port=int(os.environ.get("MYSQL_PORT", "3306")),
        user=os.environ["MYSQL_USER"],
        password=os.environ["MYSQL_PASSWORD"],
        database=os.environ.get("MYSQL_DB", "BancoMySQL"),
        charset="utf8mb4",
        cursorclass=pymysql.cursors.DictCursor,
    )

    pg_dsn = (
        f"postgresql://{os.environ['POSTGRES_USER']}:{os.environ['POSTGRES_PASSWORD']}"
        f"@127.0.0.1:5432/{os.environ['POSTGRES_DB']}"
    )

    with my_conn, psycopg.connect(pg_dsn) as pg_conn:
        with my_conn.cursor() as my_cur, pg_conn.cursor() as pg_cur:
            # Inspektera tabeller och ignorera stage_* samt vyer
            my_cur.execute("SHOW FULL TABLES")
            tables: dict[str, str] = {}
            for row in my_cur.fetchall():
                vals = list(row.values())
                name, ttype = str(vals[0]), str(vals[1]).upper()
                if ttype == "VIEW" or name.lower().startswith("stage_"):
                    continue
                tables[name.lower()] = name

            print(f"Hittade {len(tables)} bastabeller i MySQL.")

            art_map = migrate_articles(my_cur, pg_cur, tables, dry_run)
            migrate_staff(my_cur, pg_cur, tables, dry_run)
            machine_map = migrate_machines(my_cur, pg_cur, tables, dry_run)
            migrate_orders(my_cur, pg_cur, tables, art_map, dry_run)
            migrate_change_log(my_cur, pg_cur, tables, dry_run)

            if not args.no_history:
                migrate_history(my_cur, pg_cur, tables, art_map, machine_map, dry_run)

            if not dry_run:
                pg_conn.commit()
                print("=== Klart! All data är committad till PostgreSQL. ===")
            else:
                print("=== Dry-run klar! Inget skrevs till PostgreSQL. Kör med --execute för skarpt läge. ===")


if __name__ == "__main__":
    main()
