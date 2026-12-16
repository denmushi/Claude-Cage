import React, { useState } from "react";
import { BookOpen, Check, FileCode2, Folder, FolderOpen, Sparkles, Star } from "lucide-react";
import { Modal } from "./modal";
import { useTranslation } from "./interface-language.mjs";
import { PROJECT_COLORS, PROJECT_ICONS, projectAppearance } from "./workspace-state.mjs";

const ICONS = { code: FileCode2, star: Star, book: BookOpen, spark: Sparkles };

export function ProjectIcon({ icon, expanded, size = 16 }) {
  const Icon = ICONS[icon];
  if (Icon) return <Icon size={size} aria-hidden="true" />;
  return expanded ? <FolderOpen size={size} aria-hidden="true" /> : <Folder size={size} aria-hidden="true" />;
}

function labels(tr) {
  // Literal tr() calls keep these texts in the locale catalog check.
  return {
    color: { "": tr("默认"), blue: tr("蓝色"), green: tr("绿色"), yellow: tr("黄色"), red: tr("红色"), purple: tr("紫色") },
    icon: { "": tr("默认"), code: tr("代码"), star: tr("收藏"), book: tr("文档"), spark: tr("实验") },
  };
}

function Choices({ name, legend, options, value, text, onChange, autoFocus, render }) {
  return (
    <fieldset className={`project-appearance-group project-appearance-${name}s`}>
      <legend>{legend}</legend>
      <div className="project-appearance-options">
        {["", ...options].map(option => (
          <label
            key={option || "default"}
            title={text[option]}
            data-project-color={name === "color" && option ? option : undefined}
            data-default={!option ? "true" : undefined}
          >
            <input
              type="radio"
              name={`project-${name}`}
              value={option}
              aria-label={text[option]}
              checked={value === option}
              autoFocus={autoFocus && value === option}
              onChange={() => onChange(option)}
            />
            {render(option, value === option)}
          </label>
        ))}
      </div>
    </fieldset>
  );
}

export function ProjectAppearanceDialog({ project, saved, path, onSave, onClose }) {
  const tr = useTranslation();
  const [value, setValue] = useState(() => projectAppearance(saved, path));
  const text = labels(tr);
  return (
    <Modal
      title={tr("项目外观")}
      onClose={onClose}
      footer={
        <>
          <button
            type="button"
            className="project-appearance-reset"
            onClick={() => setValue({ color: "", icon: "" })}
            disabled={!value.color && !value.icon}
          >
            {tr("恢复默认")}
          </button>
          <button type="button" onClick={onClose}>{tr("取消")}</button>
          <button className="primary" type="submit" form="project-appearance">{tr("保存")}</button>
        </>
      }
    >
      <form
        id="project-appearance"
        className="modal-body project-appearance-form"
        aria-label={project}
        data-project-color={value.color || undefined}
        onSubmit={event => {
          event.preventDefault();
          onSave(value);
        }}
      >
        <div className="project-appearance-preview" aria-hidden="true">
          <ProjectIcon icon={value.icon} size={16} />
          <span>{project}</span>
        </div>
        <Choices
          name="color"
          legend={tr("颜色")}
          options={PROJECT_COLORS}
          value={value.color}
          text={text.color}
          autoFocus
          onChange={color => setValue(current => ({ ...current, color }))}
          render={(option, selected) => (
            <span className="project-appearance-swatch" aria-hidden="true">
              {selected && option && <Check size={13} strokeWidth={2.75} />}
            </span>
          )}
        />
        <Choices
          name="icon"
          legend={tr("图标")}
          options={PROJECT_ICONS}
          value={value.icon}
          text={text.icon}
          onChange={icon => setValue(current => ({ ...current, icon }))}
          render={option => <ProjectIcon icon={option} size={17} />}
        />
      </form>
    </Modal>
  );
}
