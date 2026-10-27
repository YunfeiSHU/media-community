package com.example.userservice.config;

import java.io.IOException;
import java.time.LocalDateTime;
import java.time.OffsetDateTime;
import java.time.ZoneId;
import java.time.format.DateTimeFormatter;
import java.time.format.DateTimeParseException;

import com.fasterxml.jackson.core.JsonGenerator;
import com.fasterxml.jackson.core.JsonParser;
import com.fasterxml.jackson.databind.DeserializationContext;
import com.fasterxml.jackson.databind.JsonDeserializer;
import com.fasterxml.jackson.databind.JsonSerializer;
import com.fasterxml.jackson.databind.SerializerProvider;

import org.springframework.boot.autoconfigure.jackson.Jackson2ObjectMapperBuilderCustomizer;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

/**
 * JSON 时间序列化：{@link LocalDateTime} 统一输出 RFC3339 带偏移（Asia/Shanghai），
 * 例如 {@code 2026-09-27T10:30:00+08:00}，与 Go 三服务及各 Java 服务保持一致。
 *
 * <p>库里存的是 Asia/Shanghai 墙钟时间（JDBC 连接与 MySQL 会话均为 +08:00），
 * 因此这里只补偏移量，不做时刻换算。
 *
 * <p>反序列化保持宽松：RFC3339、{@code 2026-09-27T10:30:00}、
 * {@code 2026-09-27 10:30:00} 都能解析，旧请求体/旧数据不会因为这次收敛而报错。
 */
@Configuration
public class JacksonConfig {

    static final ZoneId ZONE = ZoneId.of("Asia/Shanghai");
    private static final DateTimeFormatter SPACE_FORMAT = DateTimeFormatter.ofPattern("yyyy-MM-dd HH:mm:ss");

    @Bean
    public Jackson2ObjectMapperBuilderCustomizer jacksonCustomizer() {
        return builder -> builder
                .serializerByType(LocalDateTime.class, new Rfc3339Serializer())
                .deserializerByType(LocalDateTime.class, new TolerantDeserializer());
    }

    static class Rfc3339Serializer extends JsonSerializer<LocalDateTime> {
        @Override
        public void serialize(LocalDateTime value, JsonGenerator gen, SerializerProvider provider) throws IOException {
            gen.writeString(value.atOffset(ZONE.getRules().getOffset(value))
                    .format(DateTimeFormatter.ISO_OFFSET_DATE_TIME));
        }
    }

    static class TolerantDeserializer extends JsonDeserializer<LocalDateTime> {
        @Override
        public LocalDateTime deserialize(JsonParser parser, DeserializationContext context) throws IOException {
            String text = parser.getText().trim();
            try {
                return LocalDateTime.parse(text);
            } catch (DateTimeParseException ignored) {
                // 不是 ISO 本地时间，继续尝试空格格式
            }
            try {
                return LocalDateTime.parse(text, SPACE_FORMAT);
            } catch (DateTimeParseException ignored) {
                // 不是空格格式，继续尝试带偏移的 RFC3339
            }
            try {
                return OffsetDateTime.parse(text).atZoneSameInstant(ZONE).toLocalDateTime();
            } catch (DateTimeParseException ex) {
                throw context.weirdStringException(text, LocalDateTime.class,
                        "无法解析为 RFC3339 / 2026-09-27T10:30:00 / 2026-09-27 10:30:00");
            }
        }
    }
}
