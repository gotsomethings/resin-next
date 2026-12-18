import { useMutation, useQuery } from "@tanstack/react-query";
import { AlertTriangle, ArrowDownToLine, Database, Search, Sparkles } from "lucide-react";
import { useMemo, useState } from "react";
import { Badge } from "../../components/ui/Badge";
import { Button } from "../../components/ui/Button";
import { Card } from "../../components/ui/Card";
import { Input } from "../../components/ui/Input";
import { ToastContainer } from "../../components/ui/Toast";
import { useToast } from "../../hooks/useToast";
import { useI18n } from "../../i18n";
import { formatApiErrorMessage } from "../../lib/error-message";
import { formatDateTime } from "../../lib/time";
import { getRegionName } from "../nodes/regions";
import { getGeoIPStatus, lookupIP, updateGeoIPNow } from "./api";
import type { GeoIPLookupResult } from "./types";

function getFlagEmoji(countryCode: string) {
  if (!countryCode || countryCode.length !== 2) return "";
  const codePoints = countryCode
    .toUpperCase()
    .split("")
    .map((char) => 127397 + char.charCodeAt(0));
  return String.fromCodePoint(...codePoints);
}

function statusVariant(hasValue: boolean): "success" | "warning" {
  return hasValue ? "success" : "warning";
}

export function GeoIPPage() {
  const { t } = useI18n();
  const [singleIP, setSingleIP] = useState("");
  const [singleResult, setSingleResult] = useState<GeoIPLookupResult | null>(null);
  const { toasts, showToast, dismissToast } = useToast();

  const statusQuery = useQuery({
    queryKey: ["geoip-status"],
    queryFn: getGeoIPStatus,
    refetchInterval: 60_000,
  });

  const lookupMutation = useMutation({
    mutationFn: async () => {
      const ip = singleIP.trim();
      if (!ip) {
        throw new Error(t("请输入 IP 地址"));
      }
      return lookupIP(ip);
    },
    onSuccess: (result) => {
      setSingleResult(result);
    },
    onError: (error) => {
      showToast("error", formatApiErrorMessage(error, t));
    },
  });

  const geoipUpdateMutation = useMutation({
    mutationFn: () => updateGeoIPNow("geoip"),
    onSuccess: async () => {
      await statusQuery.refetch();
      showToast("success", t("GeoIP 数据库更新任务已执行"));
    },
    onError: (error) => {
      showToast("error", formatApiErrorMessage(error, t));
    },
  });

  const asnUpdateMutation = useMutation({
    mutationFn: () => updateGeoIPNow("asn"),
    onSuccess: async () => {
      await statusQuery.refetch();
      showToast("success", t("ASN 数据库更新任务已执行"));
    },
    onError: (error) => {
      showToast("error", formatApiErrorMessage(error, t));
    },
  });

  const ipTypeUpdateMutation = useMutation({
    mutationFn: () => updateGeoIPNow("ip_type"),
    onSuccess: async () => {
      await statusQuery.refetch();
      showToast("success", t("IP 类型库更新任务已执行"));
    },
    onError: (error) => {
      showToast("error", formatApiErrorMessage(error, t));
    },
  });

  const status = statusQuery.data;
  const hasDBTime = Boolean(status?.db_mtime);
  const hasNextSchedule = Boolean(status?.next_scheduled_update);
  const asnAvailable = Boolean(status?.asn_available);
  const hasASNTime = Boolean(status?.asn_db_mtime);
  const hasASNNext = Boolean(status?.asn_next_update);
  const ipTypeAvailable = Boolean(status?.ip_type_available);
  const hasIPTypeTime = Boolean(status?.ip_type_db_mtime);
  const hasIPTypeNext = Boolean(status?.ip_type_next_update);

  const singleRegion = useMemo(() => {
    if (!singleResult || !singleResult.region) {
      return t("（空）");
    }
    const code = singleResult.region.toUpperCase();
    const name = getRegionName(code);
    if (!name) {
      return code;
    }
    const emoji = getFlagEmoji(code);
    return `${emoji} ${code} ${name}`;
  }, [singleResult, t]);

  return (
    <section className="geoip-page">
      <header className="module-header">
        <div>
          <h2>{t("资源")}</h2>
          <p className="module-description">{t("查询 IP 所在地区，并维护 GeoIP 与 ASN 数据库")}</p>
        </div>
      </header>

      <ToastContainer toasts={toasts} onDismiss={dismissToast} />

      <Card className="platform-cards-container platform-directory-card" style={{ display: "flex", flexDirection: "column", gap: "1rem" }}>
        <div className="list-card-header">
          <h3>{t("GeoIP 与 ASN 数据库")}</h3>
        </div>

        <div className="geoip-layout">
          <Card className="geoip-status-card">
            <div className="detail-header">
              <div>
                <h3>{t("GeoIP 库状态")}</h3>
                <p>{t("当前加载时间与下一次计划更新时间")}</p>
              </div>
              <Database size={16} />
            </div>

            {statusQuery.isError ? (
              <div className="callout callout-error">
                <AlertTriangle size={14} />
                <span>{formatApiErrorMessage(statusQuery.error, t)}</span>
              </div>
            ) : null}

            <div className="geoip-status-grid">
              <div className="geoip-kv">
                <span>{t("数据库更新时间")}</span>
                <p>{hasDBTime ? formatDateTime(status?.db_mtime || "") : "-"}</p>
              </div>
              <div className="geoip-kv">
                <span>{t("下次计划更新")}</span>
                <p>{hasNextSchedule ? formatDateTime(status?.next_scheduled_update || "") : "-"}</p>
              </div>
            </div>

            <div className="geoip-actions">
              <Badge variant={statusVariant(hasDBTime)}>
                {hasDBTime ? t("数据库已加载") : t("数据库未加载")}
              </Badge>
              <Button size="sm" variant="secondary" onClick={() => void geoipUpdateMutation.mutateAsync()} disabled={geoipUpdateMutation.isPending}>
                <ArrowDownToLine size={14} className={geoipUpdateMutation.isPending ? "spin" : undefined} />
                {geoipUpdateMutation.isPending ? t("更新中...") : t("立即更新")}
              </Button>
            </div>
          </Card>

          <Card className="geoip-status-card">
            <div className="detail-header">
              <div>
                <h3>{t("ASN 库状态")}</h3>
                <p>{t("ASN 数据库加载时间与下次计划更新")}</p>
              </div>
              <Database size={16} />
            </div>

            <div className="geoip-status-grid">
              <div className="geoip-kv">
                <span>{t("ASN 数据库更新时间")}</span>
                <p>{hasASNTime ? formatDateTime(status?.asn_db_mtime || "") : "-"}</p>
              </div>
              <div className="geoip-kv">
                <span>{t("ASN 下次计划更新")}</span>
                <p>{hasASNNext ? formatDateTime(status?.asn_next_update || "") : "-"}</p>
              </div>
            </div>

            {!asnAvailable ? (
              <p className="muted" style={{ marginTop: 8, fontSize: 12, lineHeight: 1.4 }}>
                {t("ASN 库未安装，ASN 与 IP 类型筛选暂不生效")}
              </p>
            ) : null}

            <div className="geoip-actions">
              <Badge variant={statusVariant(asnAvailable)}>
                {asnAvailable ? t("ASN 数据库已加载") : t("ASN 数据库未加载")}
              </Badge>
              <Button size="sm" variant="secondary" onClick={() => void asnUpdateMutation.mutateAsync()} disabled={asnUpdateMutation.isPending || !asnAvailable}>
                <ArrowDownToLine size={14} className={asnUpdateMutation.isPending ? "spin" : undefined} />
                {asnUpdateMutation.isPending ? t("更新中...") : t("立即更新")}
              </Button>
            </div>
          </Card>

          <Card className="geoip-status-card">
            <div className="detail-header">
              <div>
                <h3>{t("IP 类型库状态")}</h3>
                <p>{t("Anonymous-IP 数据库加载时间与下次计划更新")}</p>
              </div>
              <Database size={16} />
            </div>

            <div className="geoip-status-grid">
              <div className="geoip-kv">
                <span>{t("IP 类型库更新时间")}</span>
                <p>{hasIPTypeTime ? formatDateTime(status?.ip_type_db_mtime || "") : "-"}</p>
              </div>
              <div className="geoip-kv">
                <span>{t("IP 类型库下次计划更新")}</span>
                <p>{hasIPTypeNext ? formatDateTime(status?.ip_type_next_update || "") : "-"}</p>
              </div>
            </div>

            {!ipTypeAvailable ? (
              <p className="muted" style={{ marginTop: 8, fontSize: 12, lineHeight: 1.4 }}>
                {t("IP 类型库未安装，IP 类型判断回退到 ASN 关键词")}
              </p>
            ) : null}

            <div className="geoip-actions">
              <Badge variant={statusVariant(ipTypeAvailable)}>
                {ipTypeAvailable ? t("IP 类型库已加载") : t("IP 类型库未加载")}
              </Badge>
              <Button size="sm" variant="secondary" onClick={() => void ipTypeUpdateMutation.mutateAsync()} disabled={ipTypeUpdateMutation.isPending || !ipTypeAvailable}>
                <ArrowDownToLine size={14} className={ipTypeUpdateMutation.isPending ? "spin" : undefined} />
                {ipTypeUpdateMutation.isPending ? t("更新中...") : t("立即更新")}
              </Button>
            </div>
          </Card>

          <Card className="geoip-single-card">
            <div className="detail-header">
              <div>
                <h3>{t("单 IP 查询")}</h3>
                <p>{t("输入 IP 后点击查询。")}</p>
              </div>
            </div>

            <div className="form-grid single-column" style={{ marginTop: "16px", marginBottom: "16px" }}>
              <div className="field-group">
                <div style={{ display: "flex", gap: "8px" }}>
                  <Input
                    id="geoip-single-ip"
                    placeholder={t("输入 IP 地址例如 8.8.8.8")}
                    value={singleIP}
                    onChange={(event) => setSingleIP(event.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === "Enter") {
                        e.preventDefault();
                        void lookupMutation.mutateAsync();
                      }
                    }}
                  />
                  <Button
                    variant="secondary"
                    onClick={() => void lookupMutation.mutateAsync()}
                    disabled={lookupMutation.isPending}
                    style={{ padding: "0 12px" }}
                    title={t("查询")}
                  >
                    <Search size={16} className={lookupMutation.isPending ? "spin" : undefined} />
                  </Button>
                </div>
              </div>
            </div>

            {singleResult ? (
              <div className="geoip-result">
                <div>
                  <span>IP</span>
                  <p>{singleResult.ip}</p>
                </div>
                <div>
                  <span>{t("区域")}</span>
                  <p>{singleRegion}</p>
                </div>
              </div>
            ) : (
              <div className="empty-box">
                <Sparkles size={16} />
                <p>{t("输入 IP 执行查询")}</p>
              </div>
            )}
          </Card>
        </div>
      </Card>
    </section>
  );
}
