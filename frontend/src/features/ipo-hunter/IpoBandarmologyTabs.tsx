import { useState } from "react";
import { Icon } from "@iconify/react";
import { getMmdBrokerDrilldown } from "@/lib/api/terminal";
import MmdBandarResultTab from "../mmd/MmdBandarResultTab";
import MmdBandarDetailTab from "../mmd/MmdBandarDetailTab";
import MmdBandarOtherTab from "../mmd/MmdBandarOtherTab";
import MmdBrokerModal from "../mmd/MmdBrokerModal";
import type { MmdBrokerDrilldown } from "../mmd/mmdTypes";
import IpoBigPlayerCard from "./IpoBigPlayerCard";
import type { IpoBandarmology, IpoT5Meta } from "./ipoTypes";

type SubTab = "result" | "detail" | "other";

const SUB_TABS: { id: SubTab; label: string; icon: string }[] = [
  { id: "result", label: "Result", icon: "ph:caret-circle-double-right-duotone" },
  { id: "detail", label: "Detail", icon: "ph:table-duotone" },
  { id: "other", label: "Other", icon: "ph:dots-three-circle-duotone" },
];

/**
 * Tab Bandarmologi IPO: Result / Detail / Other — memakai komponen engine MM
 * Detector yang sudah ada (payload `bandarmology` bentuknya identik), supaya
 * tidak ada duplikasi logika tampilan.
 */
export default function IpoBandarmologyTabs({
  data,
  t5meta,
  ticker,
  onSelectTicker,
  autoRetail,
  onToggleAutoRetail,
  retailOverride,
  onRetailOverrideChange,
}: {
  data: IpoBandarmology | null | undefined;
  t5meta?: IpoT5Meta;
  ticker: string;
  onSelectTicker: (t: string) => void;
  autoRetail: boolean;
  onToggleAutoRetail: () => void;
  retailOverride: string;
  onRetailOverrideChange: (v: string) => void;
}) {
  const [sub, setSub] = useState<SubTab>("result");
  const [brokerOpen, setBrokerOpen] = useState(false);
  const [brokerLoading, setBrokerLoading] = useState(false);
  const [brokerData, setBrokerData] = useState<MmdBrokerDrilldown | null>(null);

  const openBroker = (code: string) => {
    if (!code) return;
    setBrokerOpen(true);
    setBrokerLoading(true);
    setBrokerData(null);
    getMmdBrokerDrilldown<{ data?: MmdBrokerDrilldown }>(
      ticker,
      code,
      data?.date_from,
      data?.date_to
    )
      .then((res) => setBrokerData((res?.data as MmdBrokerDrilldown) || (res as unknown as MmdBrokerDrilldown)))
      .catch(() => setBrokerData(null))
      .finally(() => setBrokerLoading(false));
  };

  if (!data) {
    return (
      <div className="rounded-2xl bg-[var(--md-sys-color-surface-container)] border border-dashed border-[var(--md-sys-color-outline-variant)] p-6 text-center text-[11px] text-[var(--md-sys-color-on-surface-variant)]">
        Bandarmologi belum tersedia untuk periode ini.
      </div>
    );
  }

  return (
    <div className="space-y-2.5">
      <div className="inline-flex rounded-xl bg-[var(--md-sys-color-surface-container)] p-0.5 border border-[var(--md-sys-color-outline-variant)]">
        {SUB_TABS.map((t) => (
          <button
            key={t.id}
            type="button"
            onClick={() => setSub(t.id)}
            className={`flex items-center gap-1 px-2.5 py-1 rounded-lg text-[10px] font-extrabold uppercase tracking-wider transition cursor-pointer ${
              sub === t.id
                ? "bg-[var(--md-sys-color-primary)] text-[var(--md-sys-color-on-primary)] shadow-xs"
                : "text-[var(--md-sys-color-on-surface-variant)] hover:text-[var(--md-sys-color-on-surface)]"
            }`}
          >
            <Icon icon={t.icon} width="13" />
            {t.label}
          </button>
        ))}
      </div>

      {sub === "result" && (
        <MmdBandarResultTab
          analysisData={data}
          selectedTicker={ticker}
          onSelectTicker={onSelectTicker}
          onOpenBroker={openBroker}
        />
      )}

      {sub === "detail" && (
        <MmdBandarDetailTab
          analysisData={data}
          retailBandarAutoEnabled={autoRetail}
          setRetailBandarAutoEnabled={() => onToggleAutoRetail()}
          retailBandarManualOverride={retailOverride}
          setRetailBandarManualOverride={onRetailOverrideChange}
        />
      )}

      {sub === "other" && <MmdBandarOtherTab analysisData={data} ownership={null} selectedTicker={ticker} />}

      <IpoBigPlayerCard data={data} t5meta={t5meta} />

      <MmdBrokerModal
        open={brokerOpen}
        loading={brokerLoading}
        data={brokerData}
        onClose={() => setBrokerOpen(false)}
      />
    </div>
  );
}