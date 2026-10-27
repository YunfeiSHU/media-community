package com.example.authservice.config;

import java.time.LocalDateTime;
import java.util.Map;

import com.fasterxml.jackson.databind.ObjectMapper;
import org.junit.jupiter.api.Test;
import org.springframework.http.converter.json.Jackson2ObjectMapperBuilder;

import static org.assertj.core.api.Assertions.assertThat;

class JacksonConfigTest {

    private final ObjectMapper mapper = mapper();

    private static ObjectMapper mapper() {
        Jackson2ObjectMapperBuilder builder = Jackson2ObjectMapperBuilder.json();
        new JacksonConfig().jacksonCustomizer().customize(builder);
        return builder.build();
    }

    @Test
    void serializesLocalDateTimeAsRfc3339WithShanghaiOffset() throws Exception {
        String json = mapper.writeValueAsString(Map.of("createdAt", LocalDateTime.of(2026, 9, 27, 10, 30, 0)));

        assertThat(json).isEqualTo("{\"createdAt\":\"2026-09-27T10:30:00+08:00\"}");
    }

    @Test
    void deserializesRfc3339AndLegacyFormats() throws Exception {
        for (String text : new String[] {
                "2026-09-27T10:30:00+08:00",
                "2026-09-27T10:30:00",
                "2026-09-27 10:30:00" }) {
            LocalDateTime parsed = mapper.readValue("\"" + text + "\"", LocalDateTime.class);

            assertThat(parsed)
                    .as("输入 %s", text)
                    .isEqualTo(LocalDateTime.of(2026, 9, 27, 10, 30, 0));
        }
    }
}
