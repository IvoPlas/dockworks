#!/usr/bin/env python3
"""Forgejo-data van SQLite naar MySQL: SQL op stdout, per tabel in batches.

  gitea.db (gestopt of VACUUM INTO-kopie) ──▶ dit script ──SQL──▶ mysql --binary-mode <database>
                                                 ▲
  schema: door Forgejo zelf gemaakt (forgejo migrate op een lege database); kolommen.tsv
  = information_schema.columns van die database (tabel, kolom, data_type).

Waarom niet `forgejo dump --database mysql`: die schrijft per rij één INSERT en deed op 28-12-2026
over de helft van een database van 600 MB al meer dan 20 minuten; Forgejo stond zolang stil.

Waarden: getallen als getal, binaire kolommen als X'hex', tekst als '...' (met NO_BACKSLASH_ESCAPES
is alleen ' te verdubbelen). Tabellen of kolommen die maar aan één kant bestaan staan op stderr.

  usage: sqlite-naar-mysql.py <gitea.db> <kolommen.tsv> > data.sql
"""
import sqlite3
import sys

GETAL = {'tinyint', 'smallint', 'mediumint', 'int', 'bigint', 'decimal', 'float', 'double', 'bit'}
BINAIR = {'blob', 'tinyblob', 'mediumblob', 'longblob', 'binary', 'varbinary'}
MAX_STATEMENT = 4 * 1024 * 1024   # bytes per INSERT, ruim onder max_allowed_packet (64 MB)


def waarde(v, soort):
    if v is None:
        return 'NULL'
    if soort in GETAL:
        if isinstance(v, bytes):
            v = v.decode()
        if isinstance(v, str):
            v = {'true': 1, 'false': 0}.get(v.strip().lower(), v.strip())
        return str(v if isinstance(v, (int, float)) else (int(v) if v.lstrip('-').isdigit() else float(v)))
    if soort in BINAIR:
        b = v if isinstance(v, bytes) else str(v).encode()
        return "X'%s'" % b.hex() if b else "''"
    if isinstance(v, bytes):
        try:
            v = v.decode()
        except UnicodeDecodeError:
            return "X'%s'" % v.hex()   # ongeldige UTF-8: MySQL (strict) weigert dan, en dat zie je
    if isinstance(v, (int, float)):
        return str(v)
    return "'" + v.replace("'", "''") + "'"


def main(db, tsv):
    mysql = {}
    for regel in open(tsv, encoding='utf-8'):
        if regel.strip():
            tabel, kolom, soort = regel.rstrip('\n').split('\t')
            mysql.setdefault(tabel, {})[kolom] = soort.lower()
    bron = sqlite3.connect('file:%s?immutable=1' % db, uri=True)
    bron.text_factory = bytes
    tabellen = [r[0].decode() for r in bron.execute(
        "SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name")]
    for t in sorted(set(mysql) - set(tabellen)):
        print('alleen in MySQL (blijft leeg): %s' % t, file=sys.stderr)
    out = sys.stdout
    out.write("SET NAMES utf8mb4;\nSET sql_mode='STRICT_TRANS_TABLES,NO_ENGINE_SUBSTITUTION,NO_BACKSLASH_ESCAPES';\n"
              "SET foreign_key_checks=0;\nSET unique_checks=0;\nSET autocommit=0;\n"
              "SET sql_log_bin=0;\n")   # bulk: geen binlog (geen replica)
    for t in tabellen:
        if t not in mysql:
            print('alleen in SQLite (NIET overgezet): %s' % t, file=sys.stderr)
            continue
        kolommen = [r[1].decode() for r in bron.execute('PRAGMA table_info(`%s`)' % t)]
        mee = [k for k in kolommen if k in mysql[t]]
        for k in sorted(set(kolommen) - set(mee)):
            print('kolom alleen in SQLite (NIET overgezet): %s.%s' % (t, k), file=sys.stderr)
        soorten = [mysql[t][k] for k in mee]
        kop = 'INSERT INTO `%s` (%s) VALUES ' % (t, ','.join('`%s`' % k for k in mee))
        out.write('TRUNCATE TABLE `%s`;\n' % t)
        rijen, grootte, n = [], 0, 0
        for rij in bron.execute('SELECT %s FROM `%s`' % (','.join('`%s`' % k for k in mee), t)):
            r = '(' + ','.join(waarde(v, s) for v, s in zip(rij, soorten)) + ')'
            rijen.append(r)
            grootte += len(r) + 1
            n += 1
            if grootte > MAX_STATEMENT:
                out.write(kop + ','.join(rijen) + ';\n')
                rijen, grootte = [], 0
        if rijen:
            out.write(kop + ','.join(rijen) + ';\n')
        out.write('COMMIT;\n')
        print('%s: %d' % (t, n), file=sys.stderr)


if __name__ == '__main__':
    if len(sys.argv) != 3:
        sys.exit(__doc__)
    main(sys.argv[1], sys.argv[2])
