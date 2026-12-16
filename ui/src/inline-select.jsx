import React, { Children, useEffect, useId, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { useSelectPopup } from "./select-popup";
import { Check, ChevronDown } from "lucide-react";
import "./inline-select.css";
import { useTranslation } from "./interface-language.mjs";

// Keep keyboard focus on the control for both inline and popup lists.
export function InlineSelect({
  children,
  value,
  onValueChange,
  onOpen,
  disabled,
  editable = false,
  inline = false,
  displayLabel,
  ...props
}) {
  const tr = useTranslation();
  const id = useId();
  const root = useRef(null);
  const control = useRef(null);
  const list = useRef(null);
  const [open, setOpen] = useState(false);
  const [cursor, setCursor] = useState(null);
  const options = Children.toArray(children).flatMap((child) => {
    const group = child.type === "optgroup" ? child.props.label : null;
    return (group ? Children.toArray(child.props.children) : [child]).map(
      ({ props: option }) => ({
        value: String(option.value),
        label:
          Children.toArray(option.children).join("") || String(option.value),
        disabled: option.disabled,
        lang: option.lang,
        group,
      }),
    );
  });
  const selected = options.find((option) => option.value === String(value));
  const filtered =
    editable && !selected && value
      ? options.filter((option) =>
          (option.label + " " + option.value)
            .toLowerCase()
            .includes(value.toLowerCase()),
        )
      : options;
  // Pending saves use aria-disabled to keep keyboard focus on the trigger.
  const blocked = props["aria-disabled"] === true || props["aria-disabled"] === "true";
  const visible = open && !disabled && !blocked && filtered.length > 0;
  const active = filtered.findIndex(
    (item) => item.value === cursor && !item.disabled,
  );
  const position = useSelectPopup(
    visible && !inline,
    control,
    list,
    filtered.length,
  );
  useEffect(() => {
    if (visible && active >= 0) {
      const row = list.current.querySelector(`[data-index="${active}"]`);
      if (row.offsetTop < list.current.scrollTop)
        list.current.scrollTop = row.offsetTop;
      else if (
        row.offsetTop + row.offsetHeight >
        list.current.scrollTop + list.current.clientHeight
      )
        list.current.scrollTop =
          row.offsetTop + row.offsetHeight - list.current.clientHeight;
    }
  }, [visible, active]);
  useEffect(() => {
    if (!open) return;
    const outside = (event) => {
      if (
        !root.current.contains(event.target) &&
        !list.current?.contains(event.target)
      )
        setOpen(false);
    };
    document.addEventListener("click", outside, true);
    return () => document.removeEventListener("click", outside, true);
  }, [open]);
  const show = (next = selected?.value ?? null) => {
    if (blocked) return;
    if (!open) onOpen?.();
    setCursor(next);
    setOpen(true);
  };
  const choose = (item) => {
    if (item.disabled) return;
    control.current.focus();
    setOpen(false);
    onValueChange(item.value);
  };
  const keydown = (event) => {
    const key = event.key;
    if (blocked || event.nativeEvent.isComposing) return;
    if (key === "Tab") {
      setOpen(false);
    } else if (key === "Escape" && open) {
      event.preventDefault();
      event.stopPropagation();
      setOpen(false);
    } else if (key === "Enter" || (!editable && key === " ")) {
      if (editable && (!visible || active < 0)) return;
      event.preventDefault();
      if (!visible) show();
      else if (active >= 0) choose(filtered[active]);
      else setOpen(false);
    } else if (
      ["ArrowUp", "ArrowDown"].includes(key) ||
      (!editable && ["Home", "End"].includes(key))
    ) {
      event.preventDefault();
      const enabled = filtered.filter((item) => !item.disabled);
      const index = enabled.findIndex((item) => item.value === cursor);
      let next =
        key === "Home"
          ? 0
          : key === "End"
            ? enabled.length - 1
            : Math.min(
                enabled.length - 1,
                Math.max(0, index + (key === "ArrowUp" ? -1 : 1)),
              );
      if (!visible && selected && key.startsWith("Arrow"))
        next = enabled.indexOf(selected);
      show(enabled[next]?.value ?? null);
    }
  };
  const common = {
    ...props,
    ref: control,
    disabled,
    role: "combobox",
    "aria-expanded": visible,
    "aria-controls": visible ? id : undefined,
    "aria-activedescendant":
      visible && active >= 0 ? id + "-" + active : undefined,
    onKeyDown: keydown,
  };
  const listbox = visible && (
    <span
      ref={list}
      id={id}
      role="listbox"
      aria-label={props["aria-label"] ? tr("{0}选项", props["aria-label"]) : tr("选项")}
      className={`inline-select-list${inline ? " inline-select-list--inline" : ""}`}
      style={inline ? undefined : position}
      onMouseDown={(event) => event.preventDefault()}
      onClick={(event) => event.preventDefault()}
    >
      {filtered.map((item, index) => (
        <React.Fragment key={item.value}>
          {item.group && item.group !== filtered[index - 1]?.group && (
            <span className="inline-select-group" aria-hidden="true">
              {item.group}
            </span>
          )}
          <span
            role="option"
            id={id + "-" + index}
            data-index={index}
            data-value={item.value}
            data-active={index === active || undefined}
            aria-disabled={Boolean(item.disabled)}
            aria-selected={item === selected}
            onClick={() => choose(item)}
          >
            <span lang={item.lang} dir="auto">
              {editable && item.label !== item.value ? item.value + " · " : ""}
              {item.label}
            </span>
            {item === selected && <Check size={14} aria-hidden="true" />}
          </span>
        </React.Fragment>
      ))}
    </span>
  );
  return (
    <span ref={root} className="inline-select">
      {editable ? (
        <input
          {...common}
          aria-autocomplete="list"
          readOnly={blocked || props.readOnly}
          autoComplete="off"
          value={value}
          onClick={() => show()}
          onChange={(event) => {
            onValueChange(event.target.value);
            show(null);
          }}
        />
      ) : (
        <button
          {...common}
          type="button"
          value={value}
          className="inline-select-trigger"
          onClick={() => {
            control.current.focus();
            open ? setOpen(false) : show();
          }}
        >
          <span lang={displayLabel ? undefined : selected?.lang} dir="auto">{displayLabel ?? selected?.label ?? value}</span>
          <ChevronDown size={14} aria-hidden="true" />
        </button>
      )}
      {visible && (inline ? listbox : createPortal(listbox, document.body))}
    </span>
  );
}
